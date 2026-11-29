package server

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/queue"
)

// sessionEligibility decides who can be invited to a session on a date; see allows.
type sessionEligibility struct {
	date      string         // the session date, in the club's timezone
	anyDay    bool           // preferred days don't matter
	loc       *time.Location // the club's timezone
	dayOfWeek string         // the date's weekday; "" if the date is invalid: then nobody is eligible
	groups    map[int64]bool // the timetable's groups that have an active discipline
	invited   map[int64]bool // students with an invitation to this session, in any status
}

// allows reports whether m can be invited: they are active, in one of the timetable's groups
// that has an active discipline, have no invitation to this session yet, prefer the date's
// weekday (unless anyDay) and have no cooldown running past the date.
func (e *sessionEligibility) allows(m queue.Member) bool {
	return e.exclusion(m) == ""
}

// exclusion returns why m can't be invited (see allows), the first that applies of inactive,
// group, invited, otherDay and cooldown; or "" if they can be.
func (e *sessionEligibility) exclusion(m queue.Member) string {
	switch {
	case m.Active == 0:
		return "inactive"
	case !e.groups[m.GroupID]:
		return "group"
	case e.invited[m.ID]:
		return "invited"
	case e.dayOfWeek == "" || !e.anyDay && !slices.Contains(strings.Split(m.PreferredDays, "|"), e.dayOfWeek):
		return "otherDay"
	}

	// cooldown_until is always stored as "YYYY-MM-DD HH:MM:SS" (UTC). A cooldown ending
	// during the date, in the club's timezone, is over by then. An unreadable value keeps it
	// running.
	if m.CooldownUntil != nil {
		end, err := time.Parse(time.DateTime, *m.CooldownUntil)
		if err != nil {
			return "cooldown"
		}

		if end.In(e.loc).Format(time.DateOnly) > e.date {
			return "cooldown"
		}
	}

	return ""
}

// apart returns why m can't take their buddy along, ahead of the buddy's turn within m's
// group's quota: "noGroup" if the buddy is in no group (not in members, which are all students
// in a group, by id), "otherGroup" if in another group than m, as taking them along would give
// them a spot of m's group, or the buddy's exclusion; "" if m can. m's own exclusion doesn't
// matter: an invited student pulls up buddies for a replacement. Buddies who can't be taken
// along are still placed near m when both get a spot (see package scheduling).
func (e *sessionEligibility) apart(m queue.Member, buddyID int64, members map[int64]queue.Member) string {
	b, ok := members[buddyID]
	switch {
	case !ok:
		return "noGroup"
	case b.GroupID != m.GroupID:
		return "otherGroup"
	}

	return e.exclusion(b)
}

// takesAlong reports whether a student may take a buddy along (by id), by apart: TakesAlong
// for scheduling.Generate and scheduling.PickReplacement, so they decide as the queues show.
// members are all students in a group, by id; a student who isn't in one takes nobody along.
func (e *sessionEligibility) takesAlong(members map[int64]queue.Member) func(studentID, buddyID int64) bool {
	return func(studentID, buddyID int64) bool {
		m, ok := members[studentID]
		return ok && e.apart(m, buddyID, members) == ""
	}
}

// loadEligibility loads who can be invited to the session with sessionID on date, from the
// timetable's groups. With anyDay, preferred days don't matter. loc is the club's timezone (see
// clubLocation): read it through q, as s.db can't be used while a transaction is open.
// sessionID 0 means no session: nobody is invited yet.
func loadEligibility(q db.Querier, loc *time.Location, sessionID int64, date string, anyDay bool, timetableID int64) (*sessionEligibility, error) {
	e := &sessionEligibility{date: date, anyDay: anyDay, loc: loc, groups: map[int64]bool{}, invited: map[int64]bool{}}
	if d, ok := dayOfWeek(date); ok {
		e.dayOfWeek = strconv.Itoa(d)
	}

	groupIDs, err := db.Many[int64](q, `
		SELECT tg.group_id FROM timetable_groups tg
		WHERE tg.timetable_id = ? AND EXISTS (
			SELECT 1 FROM discipline_groups dg JOIN disciplines d ON d.id = dg.discipline_id
			WHERE dg.group_id = tg.group_id AND d.active = 1
		)`, timetableID)
	if err != nil {
		return nil, err
	}

	for _, id := range groupIDs {
		e.groups[id] = true
	}

	// Any status counts: someone who declined or let an invitation expire is not invited again
	// automatically (an admin still can). There is at most one session per date (unique
	// training_sessions.date), so this also covers being booked elsewhere that day.
	studentIDs, err := db.Many[int64](q, "SELECT DISTINCT student_id FROM invitations WHERE session_id = ?", sessionID)
	if err != nil {
		return nil, err
	}

	for _, id := range studentIDs {
		e.invited[id] = true
	}

	return e, nil
}

// filterMembers returns the members who can be invited to the session (see allows), in
// their order: pass them in queue order (queue.LoadMembers) to get the session's queue.
func (e *sessionEligibility) filterMembers(members []queue.Member) []queue.Member {
	// DeleteFunc works in place: filter a copy, so the caller's list stays whole (the schedule
	// preview shows plan.members after planning from it).
	eligible := slices.Clone(members)
	return slices.DeleteFunc(eligible, func(m queue.Member) bool { return !e.allows(m) })
}

// timeslotPrefs holds, per student, the timeslots of one timetable they prefer. A student
// without preferences may take any timeslot. Load it with loadTimeslotPrefs.
type timeslotPrefs map[int64]map[int64]bool

func loadTimeslotPrefs(q db.Querier, timetableID int64) (timeslotPrefs, error) {
	type preference struct {
		StudentID  int64 `db:"student_id"`
		TimeslotID int64 `db:"timeslot_id"`
	}

	preferences, err := db.Many[preference](q, "SELECT student_id, timeslot_id FROM student_preferred_timeslots WHERE timetable_id = ?", timetableID)
	if err != nil {
		return nil, err
	}

	out := timeslotPrefs{}
	for _, p := range preferences {
		if out[p.StudentID] == nil {
			out[p.StudentID] = map[int64]bool{}
		}

		out[p.StudentID][p.TimeslotID] = true
	}

	return out, nil
}

// allows reports whether the student may take the timeslot.
func (p timeslotPrefs) allows(studentID, timeslotID int64) bool {
	prefs := p[studentID]
	return len(prefs) == 0 || prefs[timeslotID]
}

// startTimes lists the start times of the student's preferred timeslots, in timeslot order.
// It is nil (null in a decision log) when they have no preferences.
func (p timeslotPrefs) startTimes(studentID int64, timeslots []Timeslot) []string {
	prefs := p[studentID]
	if len(prefs) == 0 {
		return nil
	}

	list := []string{}
	for _, t := range timeslots {
		if prefs[t.ID] {
			list = append(list, t.StartTime)
		}
	}

	return list
}
