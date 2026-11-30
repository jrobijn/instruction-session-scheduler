// Package queue defines the invite queue: the order in which students get a turn. Positions
// are computed in SQL (queue.sql); ties are broken in Go with a seeded hash.
package queue

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"slices"
	"strconv"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
)

//go:embed queue.sql
var membersQuery string

// Member is a row of queue.sql. API responses embed it.
type Member struct {
	ID            int64   `db:"id" json:"id"`
	FirstName     string  `db:"first_name" json:"first_name"`
	LastName      string  `db:"last_name" json:"last_name"`
	Email         string  `db:"email" json:"email"`
	Active        int64   `db:"active" json:"active"`
	PreferredDays string  `db:"preferred_days" json:"preferred_days"`
	CooldownUntil *string `db:"cooldown_until" json:"cooldown_until"` // as stored
	GroupID       int64   `db:"group_id" json:"-"`

	// Queue standing; see queue.sql for each column.
	LastTurnAt             *string `db:"last_turn_at" json:"last_turn_at"`
	QueueAt                string  `db:"queue_at" json:"-"`
	QueueReason            *string `db:"queue_reason" json:"-"`
	InviteNextPendingSince *string `db:"invite_next_pending_since" json:"-"`
	QueuePosition          int64   `db:"queue_position" json:"-"`
}

// LoadMembers returns every non-deleted student in a group, in queue order with ties broken by
// seed. It is the only way to load queue data.
func LoadMembers(q db.Querier, seed int64) ([]Member, error) {
	members, err := db.Many[Member](q, membersQuery)
	if err != nil {
		return nil, err
	}

	sortMembers(members, seed)
	return members, nil
}

// sortMembers sorts by queue_position, shuffling ties by seed. The scheduler seeds with the
// session id, so regenerating a session keeps its order.
func sortMembers(members []Member, seed int64) {
	hashes := make(map[int64]uint32, len(members))
	for _, m := range members {
		hashes[m.ID] = tieHash(seed, m.ID)
	}

	slices.SortFunc(members, func(a, b Member) int {
		return cmp.Or(
			cmp.Compare(a.QueuePosition, b.QueuePosition),
			cmp.Compare(hashes[a.ID], hashes[b.ID]),
			cmp.Compare(a.ID, b.ID),
		)
	})
}

func tieHash(seed, id int64) uint32 {
	sum := sha256.Sum256([]byte(strconv.FormatInt(seed, 10) + ":" + strconv.FormatInt(id, 10)))
	return binary.BigEndian.Uint32(sum[:4])
}
