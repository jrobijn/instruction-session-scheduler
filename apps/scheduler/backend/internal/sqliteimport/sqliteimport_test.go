package sqliteimport

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db/dbtest"
	"github.com/pressly/goose/v3"
)

// sqliteSource creates a SQLite database with the last SQLite schema (the migrations in
// testdata, as released) up to version, runs the statements in it, and returns its path.
func sqliteSource(t *testing.T, version int64, statements ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.db")
	src, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	provider, err := goose.NewProvider(goose.DialectSQLite3, src, os.DirFS("testdata/sqlite-migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), version); err != nil {
		t.Fatal(err)
	}

	for _, q := range statements {
		if _, err := src.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	return path
}

// fixture has a row in every table, with the values the import converts.
var fixture = []string{
	// Students 1 and 2 are added to their buddy group in reverse id order.
	`INSERT INTO students (id, first_name, last_name, email, created_at, cooldown_until, invite_next_at) VALUES
		(1, 'Jan', 'X', 'jan@example.test', '2026-01-01 10:00:00', '2026-03-01T09:30:00.000Z', NULL),
		(2, 'José', 'X', 'jose@example.test', '2026-01-02 10:00:00', NULL, '2026-02-01 12:00:00')`,
	"INSERT INTO instructors (id, first_name, last_name, email) VALUES (3, 'I', 'X', 'i@example.test')",
	"INSERT INTO timetables (id, name, status, is_default) VALUES (4, 'T', 'saved', 1)",
	"INSERT INTO training_sessions (id, date, day_of_week, status, timetable_id, notes) VALUES (5, '2026-01-05', 1, 'completed', 4, 'Notes')",
	"INSERT INTO session_slots (id, session_id, instructor_id) VALUES (6, 5, 3)",
	"INSERT INTO disciplines (id, name, abbreviation) VALUES (7, 'Rifle', 'R')",
	"INSERT INTO timeslots (id, timetable_id, start_time) VALUES (8, 4, '18:00')",
	"INSERT INTO groups (id, name, color) VALUES (9, 'G', '#123456')",
	`INSERT INTO invitations (id, session_id, student_id, timeslot_id, slot_id, token, status, discipline_id, group_id, invited_at, responded_at, decision_log)
		VALUES (10, 5, 1, 8, 6, 'token-10', 'confirmed', 7, 9, '2026-01-03 08:00:00', '2026-01-03 09:00:00', '{"trigger":"replacement"}')`,
	"INSERT INTO student_preferred_timeslots (student_id, timeslot_id, timetable_id) VALUES (1, 8, 4)",
	"INSERT INTO student_groups (student_id, group_id, joined_at, reactivated_at) VALUES (1, 9, '2026-01-01 10:00:00', NULL), (2, 9, '2026-01-02 10:00:00', '2026-01-04 10:00:00')",
	"INSERT INTO timetable_groups (timetable_id, group_id, percentage, position) VALUES (4, 9, 100, 0)",
	"INSERT INTO discipline_groups (discipline_id, group_id) VALUES (7, 9)",
	"INSERT INTO buddy_groups (id) VALUES (11)",
	"INSERT INTO buddy_group_members (buddy_group_id, student_id) VALUES (11, 2), (11, 1)",
	`INSERT INTO notifications (id, type, invitation_id, session_id, student_name, session_date, timeslot_start_time, read)
		VALUES (12, 'invitation_confirmed', 10, 5, 'Jan X', '2026-01-05', '18:00', 1)`,
	"UPDATE settings SET value = 'Shooting Club' WHERE key = 'club_name'",
}

func query[T any](t *testing.T, d *db.DB, q string, args ...any) T {
	t.Helper()
	v, err := db.Get[T](d, q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}

	return v
}

func TestImport(t *testing.T) {
	src := sqliteSource(t, sourceVersion, fixture...)
	dst := dbtest.Migrated(t)
	report, err := Run(t.Context(), src, dst, false)
	if err != nil || !report.Committed || len(report.Problems) != 0 {
		t.Fatalf("Run = %+v, %v", report, err)
	}

	if report.Rows["students"] != 2 || report.Rows["invitations"] != 1 || report.Rows["settings"] != 7 {
		t.Errorf("rows = %v", report.Rows)
	}

	// Every table got its rows.
	for _, table := range tables {
		if n := query[int](t, dst, "SELECT COUNT(*) FROM "+table); n == 0 || n != report.Rows[table] && table != "settings" {
			t.Errorf("%s has %d rows, report says %d", table, n, report.Rows[table])
		}
	}

	// ISO timestamps from the TypeScript days become UTC DATETIMEs; the others stay as they are.
	if got := query[string](t, dst, "SELECT cooldown_until FROM students WHERE id = 1"); got != "2026-03-01 09:30:00" {
		t.Errorf("cooldown_until = %q", got)
	}
	if got := query[string](t, dst, "SELECT invite_next_at FROM students WHERE id = 2"); got != "2026-02-01 12:00:00" {
		t.Errorf("invite_next_at = %q", got)
	}
	if got := query[string](t, dst, "SELECT date FROM training_sessions WHERE id = 5"); got != "2026-01-05" {
		t.Errorf("session date = %q", got)
	}
	if got := query[string](t, dst, "SELECT first_name FROM students WHERE id = 2"); got != "José" {
		t.Errorf("first_name = %q", got)
	}

	// Renamed columns and replaced settings.
	if got := query[int](t, dst, "SELECT is_read FROM notifications WHERE id = 12"); got != 1 {
		t.Errorf("is_read = %d", got)
	}
	if got := db.Setting(dst, "club_name", ""); got != "Shooting Club" {
		t.Errorf("club_name = %q", got)
	}

	// Buddies keep the order they were added in.
	order, err := db.Many[int64](dst, "SELECT student_id FROM buddy_group_members ORDER BY id")
	if err != nil || len(order) != 2 || order[0] != 2 || order[1] != 1 {
		t.Errorf("buddy order = %v, %v; want [2 1]", order, err)
	}

	// New rows continue after the imported ids.
	if id := query[int64](t, dst, "INSERT INTO students (first_name, last_name, email) VALUES ('New', 'X', 'new@example.test') RETURNING id"); id != 3 {
		t.Errorf("next student id = %d, want 3", id)
	}
}

// Rows MariaDB refuses are all reported, and nothing is imported.
func TestImportReportsProblems(t *testing.T) {
	src := sqliteSource(t, sourceVersion,
		// Unique in SQLite, the same email in MariaDB, which ignores case.
		"INSERT INTO students (id, first_name, last_name, email) VALUES (1, 'Jan', 'X', 'jan@example.test'), (2, 'Jan', 'Y', 'JAN@example.test')",
		"INSERT INTO instructors (id, first_name, last_name, email, created_at) VALUES (3, 'I', 'X', 'i@example.test', 'yesterday')",
		"INSERT INTO buddy_groups (id) VALUES (4)",
		"INSERT INTO buddy_group_members (buddy_group_id, student_id) VALUES (4, 1), (4, 2)",
	)
	dst := dbtest.Migrated(t)
	report, err := Run(t.Context(), src, dst, false)
	if !errors.Is(err, ErrProblems) || report.Committed {
		t.Fatalf("Run = %+v, %v; want ErrProblems", report, err)
	}

	var got []string
	for _, p := range report.Problems {
		got = append(got, p.String())
	}

	want := []string{
		"students id 2: Error 1062 (23000): Duplicate entry 'JAN@example.test' for key 'students_email'",
		`instructors id 3: created_at: "yesterday" is not a timestamp`,
		"buddy_group_members buddy_group_id 4, student_id 2: Error 1452",
	}
	if len(got) != len(want) {
		t.Fatalf("problems = %q", got)
	}

	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("problem %d = %q, want %q…", i, got[i], want[i])
		}
	}

	if n := query[int](t, dst, "SELECT COUNT(*) FROM students"); n != 0 {
		t.Errorf("%d students imported, want none", n)
	}
}

func TestImportDryRun(t *testing.T) {
	src := sqliteSource(t, sourceVersion, fixture...)
	dst := dbtest.Migrated(t)
	report, err := Run(t.Context(), src, dst, true)
	if err != nil || report.Committed || report.Rows["students"] != 2 {
		t.Fatalf("Run = %+v, %v", report, err)
	}

	if n := query[int](t, dst, "SELECT COUNT(*) FROM students"); n != 0 {
		t.Errorf("dry run imported %d students", n)
	}
	if got := db.Setting(dst, "club_name", ""); got != "Sports Club" {
		t.Errorf("dry run changed club_name to %q", got)
	}
}

func TestImportRefuses(t *testing.T) {
	full := dbtest.Migrated(t)
	if _, err := full.Exec("INSERT INTO groups (name) VALUES ('Existing')"); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		src  string
		dst  *db.DB
		want string
	}{
		"target with data":    {sqliteSource(t, sourceVersion), full, "already has data (in groups)"},
		"older SQLite schema": {sqliteSource(t, sourceVersion-1), dbtest.Migrated(t), "is at migration 4, the import needs 5"},
		"not migrated":        {sqliteSource(t, sourceVersion), dbtest.Empty(t), "check that students is empty"},
		"missing file":        {filepath.Join(t.TempDir(), "missing.db"), dbtest.Migrated(t), "open SQLite database"},
	} {
		_, err := Run(t.Context(), tc.src, tc.dst, false)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestParseTimestamp(t *testing.T) {
	for in, want := range map[string]string{
		"2026-01-02 03:04:05":       "2026-01-02 03:04:05",
		"2026-01-02T03:04:05.678Z":  "2026-01-02 03:04:05",
		"2026-01-02T05:04:05+02:00": "2026-01-02 03:04:05",
		"2026-01-02T03:04:05":       "2026-01-02 03:04:05",
		"2026-01-02 03:04:05.5":     "2026-01-02 03:04:05",
		"2026-01-02":                "2026-01-02 00:00:00",
	} {
		got, err := parseTimestamp(in)
		if err != nil || got.Format("2006-01-02 15:04:05") != want {
			t.Errorf("parseTimestamp(%q) = %v, %v; want %s", in, got, err, want)
		}
	}

	if _, err := parseTimestamp("01/02/2026"); err == nil {
		t.Error("parseTimestamp accepted 01/02/2026")
	}
}
