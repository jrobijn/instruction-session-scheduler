package scheduling

import "github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/queue"

// ReplacementInput is everything PickReplacement needs.
type ReplacementInput struct {
	Queue      []queue.Member // in queue order
	Groups     []Group        // only percentages are used
	Allows     func(studentID, timeslotID int64) bool
	Vacancy    Vacancy
	Buddies    Buddies
	TakesAlong func(studentID, buddyID int64) bool // may an invited student pull up this buddy
	Invited    map[int64]bool                      // students with an active invitation to the session
	Random     func() float64
}

// Vacancy is a spot that was given up and needs a new student.
type Vacancy struct {
	TimeslotID int64
	GroupID    int64 // of the invitation that held the spot; 0 if it was added manually
}

// ReplacementPick is the student chosen for a vacancy.
type ReplacementPick struct {
	Member  queue.Member
	GroupID int64 // the group the new invitation counts for

	// Rank is the student's position in the queue they were picked from, 1 first, out of
	// Considered students.
	Rank, Considered int

	SameGroup  bool  // picked from the vacancy's group (or the whole queue if it has none)
	PulledUpBy int64 // the invited buddy who pulled them up; 0 if none
}

// PickReplacement chooses who gets a vacancy, among the students who may take its timeslot:
//
//  1. from the vacancy's group (or the whole queue if it has none), the first in line whom an
//     invited buddy may pull up; failing that, the first in line;
//  2. otherwise the first in line of a random other group, weighted by percentage.
//
// It reports false when nobody can take the spot.
func PickReplacement(in ReplacementInput) (ReplacementPick, bool) {
	var candidates []queue.Member
	for _, m := range in.Queue {
		if in.Allows(m.ID, in.Vacancy.TimeslotID) {
			candidates = append(candidates, m)
		}
	}

	if in.Vacancy.GroupID == 0 {
		if len(candidates) == 0 {
			return ReplacementPick{}, false
		}

		return in.pickWithBuddies(candidates), true
	}

	byGroup := newPools(candidates)
	if q := byGroup.group(in.Vacancy.GroupID); len(q) > 0 {
		return in.pickWithBuddies(q), true
	}

	if byGroup.empty() {
		return ReplacementPick{}, false
	}

	percentage := map[int64]float64{}
	for _, g := range in.Groups {
		percentage[g.ID] = g.Percentage
	}

	picked := byGroup.pickWeighted(percentage, in.Random)
	q := byGroup.group(picked)
	return ReplacementPick{Member: q[0], GroupID: picked, Rank: 1, Considered: len(q)}, true
}

// pickWithBuddies applies rule 1 of PickReplacement to a non-empty queue.
func (in ReplacementInput) pickWithBuddies(q []queue.Member) ReplacementPick {
	pick := func(i int, pulledUpBy int64) ReplacementPick {
		m := q[i]
		return ReplacementPick{Member: m, GroupID: m.GroupID, Rank: i + 1, Considered: len(q), SameGroup: true, PulledUpBy: pulledUpBy}
	}

	for i, m := range q {
		for _, b := range in.Buddies[m.ID] {
			if in.Invited[b] && in.TakesAlong(b, m.ID) {
				return pick(i, b)
			}
		}
	}

	return pick(0, 0)
}
