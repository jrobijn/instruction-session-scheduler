// Package sqliteimport copies the data of a SQLite database from before the move to MariaDB
// into an empty, migrated MariaDB database, once, at the switch-over.
//
// Everything is copied in one transaction with foreign keys enforced, so the import either
// brings over every row or nothing. Rows that MariaDB refuses (a duplicate email that only
// differs in case, a timestamp it can't read) don't stop the import: each is reported, and
// with any problem the transaction is rolled back.
package sqliteimport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	_ "modernc.org/sqlite"
)

// sourceVersion is the last SQLite migration: the import reads exactly that schema.
const sourceVersion = 5

// tables lists every table in insert order: parents before the tables that reference them.
var tables = []string{
	"students", "instructors", "timetables", "training_sessions", "session_slots",
	"disciplines", "timeslots", "groups", "invitations", "student_preferred_timeslots",
	"student_groups", "timetable_groups", "discipline_groups", "buddy_groups",
	"buddy_group_members", "notifications", "settings",
}

// renamed maps a MariaDB column to its SQLite name where they differ (READ and KEY are
// reserved words in MariaDB).
var renamed = map[string]map[string]string{
	"notifications": {"is_read": "read"},
	"settings":      {"name": "key"},
}

// generated lists MariaDB columns the SQLite database doesn't have; MariaDB fills them.
// buddy_group_members.id records the order members were added in, which SQLite kept as rowid:
// rows are copied in rowid order.
var generated = map[string][]string{
	"buddy_group_members": {"id"},
}

// Problem is a row MariaDB refused, or a value that could not be converted.
type Problem struct {
	Table, Row, Err string
}

func (p Problem) String() string { return fmt.Sprintf("%s %s: %s", p.Table, p.Row, p.Err) }

// Report says what an import copied, or would have copied.
type Report struct {
	Rows      map[string]int // copied rows per table
	Problems  []Problem
	Committed bool
}

// ErrProblems means rows were refused, so nothing was imported; the Report lists them.
var ErrProblems = errors.New("rows could not be imported, so nothing was imported")

// Run copies the SQLite database at path into dst, which must be migrated and hold no data
// but the default settings. A dry run does everything but commit.
func Run(ctx context.Context, path string, dst *db.DB, dryRun bool) (Report, error) {
	report := Report{Rows: map[string]int{}}
	src, err := openSource(ctx, path)
	if err != nil {
		return report, err
	}
	defer src.Close()

	if err := checkEmpty(ctx, dst); err != nil {
		return report, err
	}

	plans := make([]plan, 0, len(tables))
	for _, table := range tables {
		p, err := planTable(ctx, src, dst, table)
		if err != nil {
			return report, err
		}

		plans = append(plans, p)
	}

	tx, err := dst.BeginTxx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback() // after Commit, a no-op

	for _, p := range plans {
		n, problems, err := p.copy(ctx, src, tx)
		if err != nil {
			return report, fmt.Errorf("copy %s: %w", p.table, err)
		}

		report.Rows[p.table] = n
		report.Problems = append(report.Problems, problems...)
	}

	if len(report.Problems) > 0 {
		return report, ErrProblems
	}

	if dryRun {
		return report, nil
	}

	if err := tx.Commit(); err != nil {
		return report, err
	}

	report.Committed = true
	return report, nil
}

// openSource opens the SQLite database read-only and checks that it is intact and at the
// schema version the import reads.
func openSource(ctx context.Context, path string) (*sql.DB, error) {
	src, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}

	var integrity string
	if err := src.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		src.Close()
		return nil, fmt.Errorf("open SQLite database %s: %w", path, err)
	}
	if integrity != "ok" {
		src.Close()
		return nil, fmt.Errorf("SQLite database %s is damaged: %s", path, integrity)
	}

	var version sql.NullInt64
	if err := src.QueryRowContext(ctx, "SELECT MAX(version_id) FROM goose_db_version WHERE is_applied = 1").Scan(&version); err != nil {
		src.Close()
		return nil, fmt.Errorf("SQLite database %s has no migration history: %w", path, err)
	}
	if version.Int64 != sourceVersion {
		src.Close()
		return nil, fmt.Errorf("SQLite database %s is at migration %d, the import needs %d: run the last SQLite version of the server on it first", path, version.Int64, sourceVersion)
	}

	return src, nil
}

func checkEmpty(ctx context.Context, dst *db.DB) error {
	for _, table := range tables {
		if table == "settings" { // seeded by the migration; the import overwrites them
			continue
		}

		var found bool
		if err := dst.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+")").Scan(&found); err != nil {
			return fmt.Errorf("check that %s is empty: %w", table, err)
		}
		if found {
			return fmt.Errorf("the MariaDB database already has data (in %s): import into an empty database", table)
		}
	}

	return nil
}

type column struct {
	name, source, dataType string // source: the SQLite column; dataType: MariaDB's DATA_TYPE
}

type plan struct {
	table   string
	columns []column
}

// planTable matches the table's MariaDB columns with its SQLite columns. Any SQLite column
// left over is an error, so no data is dropped silently.
func planTable(ctx context.Context, src *sql.DB, dst *db.DB, table string) (plan, error) {
	type targetColumn struct {
		Name     string `db:"COLUMN_NAME"`
		DataType string `db:"DATA_TYPE"`
	}

	targets, err := db.Many[targetColumn](dst, `
		SELECT COLUMN_NAME, DATA_TYPE FROM information_schema.columns
		WHERE table_schema = DATABASE() AND table_name = ?
		ORDER BY ORDINAL_POSITION`, table)
	if err != nil {
		return plan{}, err
	}
	if len(targets) == 0 {
		return plan{}, fmt.Errorf("MariaDB has no table %s: is the database migrated?", table)
	}

	sources, err := sourceColumns(ctx, src, table)
	if err != nil {
		return plan{}, err
	}

	p := plan{table: table}
	for _, t := range targets {
		if slices.Contains(generated[table], t.Name) {
			continue
		}

		name := t.Name
		if from, ok := renamed[table][t.Name]; ok {
			name = from
		}

		if !sources[name] {
			return plan{}, fmt.Errorf("SQLite table %s has no column %s", table, name)
		}

		delete(sources, name)
		p.columns = append(p.columns, column{name: t.Name, source: name, dataType: strings.ToLower(t.DataType)})
	}

	if len(sources) > 0 {
		return plan{}, fmt.Errorf("SQLite table %s has columns MariaDB lacks: %s", table, strings.Join(slices.Sorted(maps.Keys(sources)), ", "))
	}

	return p, nil
}

func sourceColumns(ctx context.Context, src *sql.DB, table string) (map[string]bool, error) {
	rows, err := src.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}

		out[name] = true
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("SQLite database has no table %s", table)
	}

	return out, rows.Err()
}

// copy inserts the table's rows in rowid order. A row MariaDB refuses becomes a Problem and
// the copy goes on: a failed statement only undoes itself, not the transaction.
func (p plan) copy(ctx context.Context, src *sql.DB, tx db.Querier) (int, []Problem, error) {
	sourceNames := make([]string, len(p.columns))
	targetNames := make([]string, len(p.columns))
	for i, c := range p.columns {
		sourceNames[i] = `"` + c.source + `"`
		targetNames[i] = c.name
	}

	insert := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		p.table, strings.Join(targetNames, ", "), strings.TrimSuffix(strings.Repeat("?, ", len(p.columns)), ", "))

	// Settings already hold the migration's defaults; the imported values replace them.
	if p.table == "settings" {
		insert += " ON DUPLICATE KEY UPDATE value = VALUES(value)"
	}

	rows, err := src.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s ORDER BY rowid", strings.Join(sourceNames, ", "), p.table))
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()

	var problems []Problem
	copied := 0
	for rows.Next() {
		values := make([]any, len(p.columns))
		ptrs := make([]any, len(p.columns))
		for i := range values {
			ptrs[i] = &values[i]
		}

		if err := rows.Scan(ptrs...); err != nil {
			return copied, problems, err
		}

		row := p.label(values)
		if err := p.convert(values); err != nil {
			problems = append(problems, Problem{p.table, row, err.Error()})
			continue
		}

		if _, err := tx.Exec(insert, values...); err != nil {
			problems = append(problems, Problem{p.table, row, err.Error()})
			continue
		}

		copied++
	}

	return copied, problems, rows.Err()
}

// convert turns SQLite's text timestamps into the form MariaDB stores, in place.
func (p plan) convert(values []any) error {
	for i, c := range p.columns {
		if c.dataType != "datetime" && c.dataType != "date" {
			continue
		}

		s, ok := values[i].(string)
		if !ok {
			if values[i] != nil {
				return fmt.Errorf("%s: %v is not a timestamp", c.name, values[i])
			}

			continue
		}

		t, err := parseTimestamp(s)
		if err != nil {
			return fmt.Errorf("%s: %w", c.name, err)
		}

		if c.dataType == "date" {
			if t.Format(time.DateOnly) != s {
				return fmt.Errorf("%s: %q is not a date", c.name, s)
			}

			continue
		}

		values[i] = t.Format(time.DateTime)
	}

	return nil
}

// parseTimestamp reads the forms the server has written: SQLite's datetime('now') and Go's
// time.DateTime (UTC), and ISO 8601 with a time zone from the server's TypeScript days.
func parseTimestamp(s string) (time.Time, error) {
	for _, layout := range []string{time.DateTime, time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05.999999999", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}

	return time.Time{}, fmt.Errorf("%q is not a timestamp", s)
}

// label names a row in a Problem by its id, or by its key columns.
func (p plan) label(values []any) string {
	var parts []string
	for i, c := range p.columns {
		if c.name == "id" {
			return fmt.Sprintf("id %v", values[i])
		}

		if strings.HasSuffix(c.name, "_id") || c.name == "name" {
			parts = append(parts, fmt.Sprintf("%s %v", c.name, values[i]))
		}
	}

	return strings.Join(parts, ", ")
}
