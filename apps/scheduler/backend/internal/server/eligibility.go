package server

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/queue"
)

// Exclusion is why a student can't be invited to a session, or a buddy can't be pulled up.
type Exclusion string

const (
	ExcludedInactive   Exclusion = "inactive"
	ExcludedGroup      Exclusion = "group" // their group isn't in the timetable or has no active discipline
	ExcludedInvited    Exclusion = "invited"
	ExcludedOtherDay   Exclusion = "otherDay"
	ExcludedCooldown   Exclusion = "cooldown"
	ExcludedNoGroup    Exclusion = "noGroup"    // apart only: the buddy is in no group
	ExcludedOtherGroup Exclusion = "otherGroup" // apart only: pulling them up would give them a spot of m's group
)

// sessionEligibility decides who can be invited to a session on a date.
type sessionEligibility struct {
	date      string         // in the club's timezone
	anyDay    bool           // preferred days don't matter
	loc       *time.Location // the club's timezone
	dayOfWeek string         // "" if the date is invalid: then nobody is eligible
	groups    map[int64]bool // the timetable's groups that have an active discipline
	invited   map[int64]bool // students with an invitation to this session, in any status
}

func (e *sessionEligibility) allows(m queue.Member) bool {
	return e.exclusion(m) == ""
}

// exclusion returns why m can't be invited, or "" if they can be.
func (e *sessionEligibility) exclusion(m queue.Member) Exclusion {
	switch {
	case m.Active == 0:
		return ExcludedInactive
	case !e.groups[m.GroupID]:
		return ExcludedGroup
	case e.invited[m.ID]:
		return ExcludedInvited
	case e.dayOfWeek == "" || !e.anyDay && !slices.Contains(strings.Split(m.PreferredDays, "|"), e.dayOfWeek):
		return ExcludedOtherDay
	}

	// A cooldown ending during the date is over by then; an unreadable one keeps running.
	if m.CooldownUntil != nil {
		end, err := time.Parse(time.DateTime, *m.CooldownUntil)
		if err != nil {
			return ExcludedCooldown
		}

		if end.In(e.loc).Format(time.DateOnly) > e.date {
			return ExcludedCooldown
		}
	}

	return ""
}

// apart returns why m can't pull up their buddy, or "" if they can. members holds all
// students in a group, by id. m's own exclusion doesn't matter: an invited student pulls up
// buddies for a replacement.
func (e *sessionEligibility) apart(m queue.Member, buddyID int64, members map[int64]queue.Member) Exclusion {
	b, ok := members[buddyID]
	switch {
	case !ok:
		return ExcludedNoGroup
	case b.GroupID != m.GroupID:
		return ExcludedOtherGroup
	}

	return e.exclusion(b)
}

// takesAlong is the scheduling TakesAlong func, built on apart so scheduling and the queue
// views agree.
func (e *sessionEligibility) takesAlong(members map[int64]queue.Member) func(studentID, buddyID int64) bool {
	return func(studentID, buddyID int64) bool {
		m, ok := members[studentID]
		return ok && e.apart(m, buddyID, members) == ""
	}
}

// loadEligibility loads who can be invited to the session on date. loc is the club's timezone;
// read it through q, as s.db can't be used while a transaction is open. sessionID 0 means no
// session yet.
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
	// automatically. With one session per date, this also covers being booked elsewhere that day.
	studentIDs, err := db.Many[int64](q, "SELECT DISTINCT student_id FROM invitations WHERE session_id = ?", sessionID)
	if err != nil {
		return nil, err
	}

	for _, id := range studentIDs {
		e.invited[id] = true
	}

	return e, nil
}

// filterMembers returns the members who can be invited, keeping their order.
func (e *sessionEligibility) filterMembers(members []queue.Member) []queue.Member {
	// DeleteFunc works in place: clone, as the schedule preview still shows the full list.
	eligible := slices.Clone(members)
	return slices.DeleteFunc(eligible, func(m queue.Member) bool { return !e.allows(m) })
}

// timeslotPrefs holds, per student, their preferred timeslots of one timetable. A student
// without preferences may take any timeslot.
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

func (p timeslotPrefs) allows(studentID, timeslotID int64) bool {
	prefs := p[studentID]
	return len(prefs) == 0 || prefs[timeslotID]
}

// startTimes lists the start times of the student's preferred timeslots; nil (null in a
// decision log) if they have none.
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
