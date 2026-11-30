// Package db opens the SQLite database and scans query results into typed values.
//
// Structs are scanned by column name: every selected column needs a field with a matching
// `db:"column"` tag (name computed columns with AS). Fields filled in by Go are `db:"-"`.
package db

import (
	"database/sql"
	"errors"
	"net/url"

	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

type DB struct {
	*sqlx.DB
	path string
}

// Querier is satisfied by both *DB and *sqlx.Tx.
type Querier interface {
	sqlx.Queryer
	sqlx.Execer
}

func Open(path string) (*DB, error) {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")

	// modernc registers as "sqlite", which sqlx does not know uses ? placeholders.
	sqlx.BindDriver("sqlite", sqlx.QUESTION)
	sqlDB, err := sqlx.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}

	// One connection serializes all statements. Never query the *DB while holding a Tx from
	// it: that deadlocks.
	sqlDB.SetMaxOpenConns(1)
	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, err
	}

	return &DB{DB: sqlDB, path: path}, nil
}

// Many scans every row into a T, a struct or a single-column value. It never returns nil, so
// an empty result encodes as [].
func Many[T any](q Querier, query string, args ...any) ([]T, error) {
	out := []T{}
	if err := sqlx.Select(q, &out, query, args...); err != nil {
		return nil, err
	}

	return out, nil
}

// One scans the first row into a T; found is false if there is none.
func One[T any](q Querier, query string, args ...any) (v T, found bool, err error) {
	err = sqlx.Get(q, &v, query, args...)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}

	return v, err == nil, err
}

// Get is One for queries that must return a row, such as INSERT … RETURNING: a missing row is
// sql.ErrNoRows.
func Get[T any](q Querier, query string, args ...any) (v T, err error) {
	err = sqlx.Get(q, &v, query, args...)
	return v, err
}

// Setting reads a value from the settings table, falling back to def.
func Setting(q Querier, key, def string) string {
	var v string
	if err := q.QueryRowx("SELECT value FROM settings WHERE key = ?", key).Scan(&v); err != nil || v == "" {
		return def
	}

	return v
}

// InTx runs fn in a transaction, committing on success and rolling back on error or panic.
func (d *DB) InTx(fn func(tx *sqlx.Tx) error) (err error) {
	tx, err := d.Beginx()
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
		if err != nil {
			tx.Rollback()
		} else {
			err = tx.Commit()
		}
	}()

	return fn(tx)
}
