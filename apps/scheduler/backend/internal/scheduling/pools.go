package scheduling

import (
	"math"
	"slices"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/queue"
)

// pools is a queue split per group, keeping queue order. Groups are ordered by their first
// member.
type pools struct {
	order   []int64
	byGroup map[int64][]queue.Member
}

func newPools(members []queue.Member) *pools {
	p := &pools{byGroup: map[int64][]queue.Member{}}
	for _, m := range members {
		if _, seen := p.byGroup[m.GroupID]; !seen {
			p.order = append(p.order, m.GroupID)
		}

		p.byGroup[m.GroupID] = append(p.byGroup[m.GroupID], m)
	}

	return p
}

// group returns a group's queue, nil if empty. Callers must not modify it.
func (p *pools) group(groupID int64) []queue.Member { return p.byGroup[groupID] }

func (p *pools) empty() bool { return len(p.order) == 0 }

// pickWeighted picks a group with members left. Call only when !empty().
func (p *pools) pickWeighted(weightByGroup map[int64]float64, random func() float64) int64 {
	return weightedPickGroup(p.order, weightByGroup, random)
}

// pop removes and returns the first member of a non-empty group, dropping the group once empty.
func (p *pools) pop(groupID int64) queue.Member {
	q := p.byGroup[groupID]
	if len(q) == 1 {
		delete(p.byGroup, groupID)
		p.order = slices.DeleteFunc(p.order, func(g int64) bool { return g == groupID })
	} else {
		p.byGroup[groupID] = q[1:]
	}

	return q[0]
}

// weightedPickGroup picks a group id weighted by weightByGroup, uniformly if all weights are 0.
func weightedPickGroup(groupIDs []int64, weightByGroup map[int64]float64, random func() float64) int64 {
	weights := make([]float64, len(groupIDs))
	total := 0.0
	for i, g := range groupIDs {
		weights[i] = math.Max(0, weightByGroup[g])
		total += weights[i]
	}
	if total <= 0 {
		return groupIDs[int(math.Floor(random()*float64(len(groupIDs))))]
	}

	r := random() * total
	for i, g := range groupIDs {
		r -= weights[i]
		if r < 0 {
			return g
		}
	}

	return groupIDs[len(groupIDs)-1]
}
