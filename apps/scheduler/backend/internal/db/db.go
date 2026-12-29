// Package db opens the scheduler's MariaDB database and scans query results into typed values.
// Its schema lives in the database folder at the repository root.
//
// Structs are scanned by column name: every selected column needs a field with a matching
// `db:"column"` tag (name computed columns with AS). Fields filled in by Go are `db:"-"`.
//
// DATETIME and DATE columns scan as strings in the form "2006-01-02 15:04:05" and
// "2006-01-02", in UTC.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
	"github.com/jrobijn/instruction-session-scheduler/database"
)

type DB struct {
	*sqlx.DB
}

// Querier is satisfied by both *DB and *sqlx.Tx.
type Querier interface {
	sqlx.Queryer
	sqlx.Execer
}

// Open connects to the database a DSN names, such as "user:pass@tcp(host:3306)/scheduler",
// with the session settings of database.Config.
func Open(dsn string) (*DB, error) {
	cfg, err := database.Config(dsn)
	if err != nil {
		return nil, err
	}

	sqlDB, err := sqlx.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}

	sqlDB.SetMaxOpenConns(10)
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetConnMaxLifetime(5 * time.Minute) // well within the server's wait_timeout
	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, err
	}

	return &DB{DB: sqlDB}, nil
}

// CheckSchema fails unless the database is at exactly the migration this build was made with.
// The migrations don't run with the server but before it, and every app is deployed from the
// same commit (see database/README.md), so any other version means a deploy went wrong.
func (d *DB) CheckSchema(ctx context.Context) error {
	want, err := database.Latest("scheduler")
	if err != nil {
		return err
	}

	got, err := database.Version(ctx, d.DB.DB)
	if err != nil {
		return err
	}

	switch {
	case got < want:
		return fmt.Errorf("database is at migration %d, this version of the scheduler needs %d: run the migrations first (see database/README.md)", got, want)
	case got > want:
		return fmt.Errorf("database is at migration %d, this version of the scheduler needs %d: it was migrated for a newer version (see database/README.md)", got, want)
	}

	return nil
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
	if err := q.QueryRowx("SELECT value FROM settings WHERE name = ?", key).Scan(&v); err != nil || v == "" {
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
