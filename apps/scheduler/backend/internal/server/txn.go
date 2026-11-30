package server

import (
	"time"

	"github.com/jmoiron/sqlx"
)

// txn is a unit of work for operations that call each other, such as expiring an invitation
// and inviting a replacement. Queries run on q; side effects are queued with afterCommit, so a
// rollback leaves no trace. It has no *Server, as a query on s.db would deadlock.
type txn struct {
	q     *sqlx.Tx
	now   time.Time // the server clock when the transaction began
	after []func(s *Server)
}

// afterCommit queues f to run after commit, outside the transaction. f logs its own errors.
func (t *txn) afterCommit(f func(s *Server)) {
	t.after = append(t.after, f)
}

// inTx runs fn in a transaction and, once that has committed, the side effects fn queued.
func (s *Server) inTx(fn func(t *txn) error) error {
	t := &txn{now: s.now()}
	err := s.db.InTx(func(tx *sqlx.Tx) error {
		t.q = tx
		return fn(t)
	})
	if err != nil {
		return err
	}

	for _, f := range t.after {
		f(s)
	}

	return nil
}
