package server

import (
	"net/http"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/queue"
	"github.com/jrobijn/instruction-session-scheduler/internal/httpx"
)

// Queues per timetable group: who can be invited, in the order the scheduler takes them, and
// who can't and why. Shown as of today on the timetable, and for its date in a session's
// schedule preview.

// QueueGroup is a timetable group's queue for a date.
type QueueGroup struct {
	GroupID     int64        `json:"group_id"`
	GroupName   string       `json:"group_name"`
	GroupColor  string       `json:"group_color"`
	Percentage  int64        `json:"percentage"`
	Queue       []QueueEntry `json:"queue"`       // who can be invited, in queue order
	Unavailable []QueueEntry `json:"unavailable"` // the others, also in queue order
}

// QueueEntry is a student in a group's queue.
type QueueEntry struct {
	ID                 int64          `json:"id"`
	FirstName          string         `json:"first_name"`
	LastName           string         `json:"last_name"`
	Position           *int           `json:"queue_position"` // 1-based in the group's queue; nil if unavailable
	LastTurnAt         *string        `json:"last_turn_at"`
	CooldownUntil      *string        `json:"cooldown_until"` // as stored
	InviteNext         bool           `json:"invite_next"`
	QueueOverride      *QueueOverride `json:"queue_override"`
	BuddyGroupID       *int64         `json:"buddy_group_id"`
	Buddies            []QueueBuddy   `json:"buddies"`
	PreferredTimeslots []string       `json:"preferred_timeslots"` // start times; null if no preference
	Unavailable        Exclusion      `json:"unavailable"`         // "" if in the queue
}

// QueueOverride says which event placed a member at the back of the queue.
type QueueOverride struct {
	Reason string `json:"reason"` // joined, reactivated or cooldown
	At     string `json:"at"`
}

// QueueBuddy is a buddy of a student in a queue.
type QueueBuddy struct {
	Buddy
	Apart Exclusion `json:"apart"` // "" if they can be pulled up
}

// loadQueues lists the queue of each of the timetable's groups, in configured order, and
// returns the timetable's timeslots. members are all students in a group, in queue order.
func loadQueues(q db.Querier, eligibility *sessionEligibility, members []queue.Member, timetableID int64) ([]QueueGroup, []Timeslot, error) {
	groups, err := timetableGroups(q, timetableID)
	if err != nil {
		return nil, nil, err
	}

	timeslots, err := timetableTimeslots(q, timetableID)
	if err != nil {
		return nil, nil, err
	}

	prefs, err := loadTimeslotPrefs(q, timetableID)
	if err != nil {
		return nil, nil, err
	}

	buddyGroups, err := loadBuddyGroups(q)
	if err != nil {
		return nil, nil, err
	}

	memberByID := map[int64]queue.Member{}
	for _, m := range members {
		memberByID[m.ID] = m
	}

	buddyGroupOf := map[int64]int64{}
	for id, members := range buddyGroups {
		for _, b := range members {
			buddyGroupOf[b.ID] = id
		}
	}

	out := make([]QueueGroup, len(groups))
	for i, g := range groups {
		out[i] = QueueGroup{
			GroupID: g.GroupID, GroupName: g.GroupName, GroupColor: g.GroupColor, Percentage: g.Percentage,
			Queue: []QueueEntry{}, Unavailable: []QueueEntry{},
		}
		for _, m := range members {
			if m.GroupID != g.GroupID {
				continue
			}

			e := QueueEntry{
				ID: m.ID, FirstName: m.FirstName, LastName: m.LastName,
				LastTurnAt:         m.LastTurnAt,
				CooldownUntil:      m.CooldownUntil,
				InviteNext:         m.InviteNextPendingSince != nil,
				PreferredTimeslots: prefs.startTimes(m.ID, timeslots),
				Unavailable:        eligibility.exclusion(m),
			}
			if m.QueueReason != nil {
				e.QueueOverride = &QueueOverride{Reason: *m.QueueReason, At: m.QueueAt}
			}

			if e.Unavailable != "" {
				out[i].Unavailable = append(out[i].Unavailable, e)
				continue
			}

			position := len(out[i].Queue) + 1
			e.Position = &position
			if bg, ok := buddyGroupOf[m.ID]; ok {
				e.BuddyGroupID = &bg
				for _, b := range buddyGroups[bg] {
					if b.ID == m.ID {
						continue
					}

					e.Buddies = append(e.Buddies, QueueBuddy{Buddy: b, Apart: eligibility.apart(m, b.ID, memberByID)})
				}
			}

			out[i].Queue = append(out[i].Queue, e)
		}
	}

	return out, timeslots, nil
}

// queueSeed breaks ties in queues shown outside a session: the id of the next unsent session,
// so they match its order; 0 without one.
func (s *Server) queueSeed(q db.Querier) (int64, error) {
	seed, _, err := db.One[int64](q, `
		SELECT id FROM training_sessions
		WHERE status IN ('draft', 'scheduled') AND date >= ?
		ORDER BY date LIMIT 1`, s.now().In(clubLocation(q)).Format(time.DateOnly))
	return seed, err
}

func (s *Server) queueRoutes() {
	s.adminRoute("GET /api/timetables/{id}/queues", func(w http.ResponseWriter, r *http.Request) error {
		timetableID, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Timetable not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM timetables WHERE id = ?", timetableID)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Timetable not found")
			return nil
		}

		seed, err := s.queueSeed(s.db)
		if err != nil {
			return err
		}

		// As of today, for no session: preferred days don't matter and a cooldown ending today
		// is over.
		loc := clubLocation(s.db)
		eligibility, err := loadEligibility(s.db, loc, 0, s.now().In(loc).Format(time.DateOnly), true, timetableID)
		if err != nil {
			return err
		}

		members, err := queue.LoadMembers(s.db, seed)
		if err != nil {
			return err
		}

		groups, timeslots, err := loadQueues(s.db, eligibility, members, timetableID)
		if err != nil {
			return err
		}

		httpx.OK(w, map[string]any{
			"timeslots": timeslots,
			"groups":    groups,
		})
		return nil
	})
}
