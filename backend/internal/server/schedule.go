package server

import (
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/httpx"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/queue"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/scheduling"
)

// POST /api/sessions/:id/generate-schedule and GET /api/sessions/:id/schedule-preview. Who is
// invited where is decided by scheduling.Generate; planSchedule loads its input and assigns
// instructor spots. Generating writes the plan as invitations; previewing shows each group's
// queue for the session with who the plan invites, and writes nothing, so it shows exactly
// what generating would do at that moment.

// ScheduledInvitation is an invitation created by generating a schedule.
type ScheduledInvitation struct {
	StudentID  int64  `json:"student_id"`
	FirstName  string `json:"first_name"`
	LastName   string `json:"last_name"`
	Token      string `json:"token"`
	TimeslotID int64  `json:"timeslot_id"`
	SlotID     int64  `json:"slot_id"`
	StartTime  string `json:"start_time"`
	GroupID    int64  `json:"group_id"`
}

// schedulePlan is what generating a session's schedule would do.
type schedulePlan struct {
	totalSlots  int
	manual      int // manually-added invitations, which are kept
	invitations []plannedInvitation

	// members are all students in a group, in the session's queue order; eligibility decided
	// which of them could be invited; quotas are the timetable's groups with their slots;
	// skipped the students up for a spot who could not be placed (see scheduling.Result).
	members     []queue.Member
	eligibility *sessionEligibility
	quotas      []scheduling.Group
	skipped     []queue.Member
}

// plannedInvitation is a student placed in a free instructor spot of a timeslot.
type plannedInvitation struct {
	placement scheduling.Placement
	timeslot  Timeslot
	slotID    int64
	log       batchLog
}

// planSchedule plans the schedule of session. Unless the session can't be scheduled, it first
// deletes the session's auto-generated invitations, as regenerating replaces them: the caller
// commits tx to keep the plan, or rolls it back to only look at it. problem is a message for a
// 400 when the session can't be scheduled; then nothing has been changed.
func planSchedule(tx *sqlx.Tx, session Session) (plan schedulePlan, problem string, err error) {
	if session.Status != "draft" && session.Status != "scheduled" {
		return plan, "A schedule can only be generated before invitations are sent", nil
	}

	if session.TimetableID == nil {
		return plan, "No timetable attached to this session", nil
	}

	timetableID := *session.TimetableID
	instructorCount, err := db.Get[int64](tx, "SELECT COUNT(*) FROM session_slots WHERE session_id = ? AND removed = 0", session.ID)
	if err != nil {
		return plan, "", err
	}

	if instructorCount == 0 {
		return plan, "No instructors assigned for this session", nil
	}

	timeslots, err := timetableTimeslots(tx, timetableID)
	if err != nil {
		return plan, "", err
	}

	if len(timeslots) == 0 {
		return plan, "No timeslots defined in the attached timetable", nil
	}

	plan.totalSlots = len(timeslots) * int(instructorCount)

	// Manually-added invitations (group_id IS NULL) are kept; auto-generated ones are redone.
	type manualInvitation struct {
		TimeslotID int64 `db:"timeslot_id"`
		SlotID     int64 `db:"slot_id"`
	}

	manual, err := db.Many[manualInvitation](tx, "SELECT timeslot_id, slot_id FROM invitations WHERE session_id = ? AND group_id IS NULL", session.ID)
	if err != nil {
		return plan, "", err
	}

	plan.manual = len(manual)

	timetableGroups, err := timetableGroups(tx, timetableID)
	if err != nil {
		return plan, "", err
	}

	if len(timetableGroups) == 0 {
		return plan, "No groups assigned to this timetable", nil
	}

	groupName, groupColor := map[int64]string{}, map[int64]string{}
	for _, tg := range timetableGroups {
		groupName[tg.GroupID], groupColor[tg.GroupID] = tg.GroupName, tg.GroupColor
	}

	groups := scheduling.AllocateSlots(plan.totalSlots-len(manual), schedulingGroups(timetableGroups))
	plan.quotas = groups
	quotaLabel := map[int64]string{}
	for _, g := range groups {
		quotaLabel[g.ID] = fmt.Sprintf("%d slots (%d%%)", g.Slots, int64(g.Percentage))
	}

	type assignedInstructor struct {
		ID     int64 `db:"id"`
		SlotID int64 `db:"slot_id"`
	}

	instructors, err := db.Many[assignedInstructor](tx, `
		SELECT i.id, ss.id AS slot_id FROM instructors i
		JOIN session_slots ss ON ss.instructor_id = i.id
		WHERE ss.session_id = ? AND ss.removed = 0
		ORDER BY i.last_name ASC, i.first_name ASC`, session.ID)
	if err != nil {
		return plan, "", err
	}

	// Free instructor slots per timeslot, in instructor order. Every timeslot has one spot per
	// instructor; spots of manual invitations are taken.
	type spotKey struct{ timeslotID, slotID int64 }
	taken := map[spotKey]bool{}
	for _, mi := range manual {
		taken[spotKey{mi.TimeslotID, mi.SlotID}] = true
	}

	freeSlots := make([][]int64, len(timeslots))
	timeslotCapacity := make([]scheduling.Timeslot, len(timeslots))
	for ti, ts := range timeslots {
		for _, in := range instructors {
			if !taken[spotKey{ts.ID, in.SlotID}] {
				freeSlots[ti] = append(freeSlots[ti], in.SlotID)
			}
		}

		timeslotCapacity[ti] = scheduling.Timeslot{ID: ts.ID, Capacity: len(freeSlots[ti])}
	}

	prefs, err := loadTimeslotPrefs(tx, timetableID)
	if err != nil {
		return plan, "", err
	}

	buddies, err := loadBuddies(tx)
	if err != nil {
		return plan, "", err
	}

	// The auto-generated invitations go before the queue is read: as counted invitations they
	// would otherwise make everyone in the current schedule look like they just had a turn.
	if _, err := tx.Exec("DELETE FROM invitations WHERE session_id = ? AND group_id IS NOT NULL", session.ID); err != nil {
		return plan, "", err
	}

	plan.eligibility, err = loadEligibility(tx, clubLocation(tx), session.ID, session.Date, false, timetableID)
	if err != nil {
		return plan, "", err
	}

	plan.members, err = queue.LoadMembers(tx, session.ID)
	if err != nil {
		return plan, "", err
	}

	eligibleMembers := plan.eligibility.filterMembers(plan.members)
	if len(eligibleMembers) == 0 && len(manual) == 0 {
		return plan, "No eligible students found. Ensure students have group memberships with access to disciplines.", nil
	}

	memberByID := map[int64]queue.Member{}
	for _, m := range plan.members {
		memberByID[m.ID] = m
	}

	result := scheduling.Generate(scheduling.Input{
		Queue:      eligibleMembers,
		Groups:     groups,
		Timeslots:  timeslotCapacity,
		Allows:     prefs.allows,
		Buddies:    buddies,
		TakesAlong: plan.eligibility.takesAlong(memberByID),
		Seed:       session.ID, // regenerating the same session yields the same overflow picks
	})

	plan.skipped = result.Skipped

	// Each placed student gets the first free instructor spot of their timeslot.
	days := clubDays(tx)
	for _, p := range result.Placements {
		st := p.Member
		slotID := freeSlots[p.Timeslot][0]
		freeSlots[p.Timeslot] = freeSlots[p.Timeslot][1:]

		var quota, pulledUpBy, placedNear string
		if !p.Overflow {
			quota = quotaLabel[p.GroupID]
		}

		if p.PulledUpBy != nil {
			pulledUpBy = p.PulledUpBy.FirstName + " " + p.PulledUpBy.LastName
		}

		if p.PlacedNear != nil {
			placedNear = p.PlacedNear.FirstName + " " + p.PlacedNear.LastName
		}

		plan.invitations = append(plan.invitations, plannedInvitation{
			placement: p,
			timeslot:  timeslots[p.Timeslot],
			slotID:    slotID,
			log: batchLog{
				candidateLog: candidateLog{
					Trigger:              "batch_schedule",
					LastTurnAt:           st.LastTurnAt,
					InviteNext:           st.InviteNextPendingSince != nil,
					CandidateRank:        p.Rank,
					CandidatesConsidered: p.Considered,
					GroupName:            groupName[p.GroupID],
					GroupColor:           groupColor[p.GroupID],
					PreferredTimeslots:   prefs.startTimes(st.ID, timeslots),
					PreferredDays:        preferredDays(st.PreferredDays, days),
					BuddyPulledUpBy:      pulledUpBy,
				},
				GroupQuota:      quota,
				Overflow:        p.Overflow,
				BuddyPlacedNear: placedNear,
			},
		})
	}

	return plan, "", nil
}

func (s *Server) handleGenerateSchedule(w http.ResponseWriter, r *http.Request) error {
	sessionID, ok := pathID(r, "id")
	if !ok {
		httpx.Error(w, http.StatusNotFound, "Training session not found")
		return nil
	}

	session, found, err := getSession(s.db, sessionID)
	if err != nil {
		return err
	}
	if !found {
		httpx.Error(w, http.StatusNotFound, "Training session not found")
		return nil
	}

	// From here on everything runs in one transaction, so a failed regeneration leaves the
	// current schedule in place. No queries on s.db until it is committed (see db.Open).
	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit

	plan, problem, err := planSchedule(tx, session)
	if err != nil {
		return err
	}
	if problem != "" {
		httpx.Error(w, http.StatusBadRequest, problem)
		return nil
	}

	invited := []ScheduledInvitation{}
	for _, pi := range plan.invitations {
		st := pi.placement.Member
		token := uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO invitations (session_id, student_id, timeslot_id, slot_id, token, group_id, decision_log)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, sessionID, st.ID, pi.timeslot.ID, pi.slotID, token, pi.placement.GroupID, encodeJSON(pi.log)); err != nil {
			return err
		}
		invited = append(invited, ScheduledInvitation{
			StudentID: st.ID, FirstName: st.FirstName, LastName: st.LastName, Token: token,
			TimeslotID: pi.timeslot.ID, SlotID: pi.slotID, StartTime: pi.timeslot.StartTime, GroupID: pi.placement.GroupID,
		})
	}

	if _, err := tx.Exec("UPDATE training_sessions SET status = 'scheduled' WHERE id = ?", sessionID); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	s.broadcastSessionReload(sessionID)
	s.broadcastSessionCounts(sessionID)

	httpx.OK(w, map[string]any{
		"session_id":       sessionID,
		"total_slots":      plan.totalSlots,
		"students_invited": len(invited) + plan.manual,
		"invitations":      invited,
	})
	return nil
}

func (s *Server) handleSchedulePreview(w http.ResponseWriter, r *http.Request) error {
	sessionID, ok := pathID(r, "id")
	if !ok {
		httpx.Error(w, http.StatusNotFound, "Training session not found")
		return nil
	}

	session, found, err := getSession(s.db, sessionID)
	if err != nil {
		return err
	}
	if !found {
		httpx.Error(w, http.StatusNotFound, "Training session not found")
		return nil
	}

	// planSchedule deletes the current auto-generated invitations; the preview only rolls back.
	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	plan, problem, err := planSchedule(tx, session)
	if err != nil {
		return err
	}
	if problem != "" {
		httpx.Error(w, http.StatusBadRequest, problem)
		return nil
	}

	// The queues as the plan saw them, as the timetable's queues show them.
	groups, timeslots, err := loadQueues(tx, plan.eligibility, plan.members, *session.TimetableID)
	if err != nil {
		return err
	}

	// studentSchedule is what generating the schedule would do with a student in the queue.
	// Outcome is "invited", at StartTime (Overflow when that is with a spot left over beyond the
	// group quotas), or "skipped": up for a spot, but none of the timeslots they allow had room.
	type studentSchedule struct {
		Outcome   string `json:"outcome"`
		StartTime string `json:"start_time,omitempty"`
		Overflow  bool   `json:"overflow"`
	}

	// schedulePreview is what generating a session's schedule would do with the queues it plans
	// from: what only a session (its instructors and date) can tell, beyond the queues themselves.
	type schedulePreview struct {
		TotalSlots      int `json:"total_slots"`
		StudentsInvited int `json:"students_invited"` // including the manually-added ones, which are kept

		// Slots is each timetable group's quota of the spots, by group id.
		Slots map[int64]int `json:"slots"`

		// Students is what happens to each student who would be invited or was skipped, by student
		// id. Students in the queue who aren't listed don't get a spot.
		Students map[int64]studentSchedule `json:"students"`
	}

	preview := schedulePreview{
		TotalSlots:      plan.totalSlots,
		StudentsInvited: len(plan.invitations) + plan.manual,
		Slots:           map[int64]int{},
		Students:        map[int64]studentSchedule{},
	}
	for _, q := range plan.quotas {
		preview.Slots[q.ID] = q.Slots
	}

	for _, pi := range plan.invitations {
		preview.Students[pi.placement.Member.ID] = studentSchedule{Outcome: "invited", StartTime: pi.timeslot.StartTime, Overflow: pi.placement.Overflow}
	}

	for _, m := range plan.skipped {
		preview.Students[m.ID] = studentSchedule{Outcome: "skipped"}
	}

	httpx.OK(w, map[string]any{
		"session_id": sessionID,
		"timeslots":  timeslots,
		"groups":     groups,
		"schedule":   preview,
	})
	return nil
}
