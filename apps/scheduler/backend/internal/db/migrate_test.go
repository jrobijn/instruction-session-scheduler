package db

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

func openTemp(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { d.Close() })
	return d, path
}

func latestVersion(t *testing.T) int64 {
	t.Helper()
	files, err := fs.Glob(migrations(), "*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations embedded: %v", err)
	}

	return int64(len(files))
}

func dbVersion(t *testing.T, d *DB) int64 {
	t.Helper()
	var v int64
	if err := d.QueryRow("SELECT MAX(version_id) FROM goose_db_version WHERE is_applied = 1").Scan(&v); err != nil {
		t.Fatal(err)
	}

	return v
}

func TestMigrateFreshDatabase(t *testing.T) {
	d, path := openTemp(t)
	ctx := context.Background()
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := dbVersion(t, d), latestVersion(t); got != want {
		t.Fatalf("version = %d, want %d", got, want)
	}
	if got := Setting(d, "club_name", ""); got != "Sports Club" {
		t.Fatalf("club_name = %q, want seeded default", got)
	}
	if backups, _ := filepath.Glob(path + ".bak-*"); len(backups) != 0 {
		t.Fatalf("empty database should not be backed up, got %v", backups)
	}

	// A second run has nothing to do.
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateBacksUpDatabaseWithData(t *testing.T) {
	d, path := openTemp(t)
	ctx := context.Background()
	provider, err := goose.NewProvider(goose.DialectSQLite3, d.DB.DB, migrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO students (first_name, last_name, email) VALUES ('A', 'B', 'a@example.com')"); err != nil {
		t.Fatal(err)
	}

	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := dbVersion(t, d), latestVersion(t); got != want {
		t.Fatalf("version = %d, want %d", got, want)
	}
	if _, err := os.Stat(path + ".bak-v1"); err != nil {
		t.Fatalf("expected backup before migrating: %v", err)
	}
}

func TestMigrateRefusesPreGooseDatabase(t *testing.T) {
	d, path := openTemp(t)
	if _, err := d.Exec("CREATE TABLE students (id INTEGER PRIMARY KEY, first_name TEXT)"); err != nil {
		t.Fatal(err)
	}

	err := d.Migrate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no migration history") {
		t.Fatalf("err = %v, want no-migration-history error", err)
	}
	if backups, _ := filepath.Glob(path + ".bak-*"); len(backups) != 0 {
		t.Fatalf("refused database should not be backed up, got %v", backups)
	}
}

func TestMigrateRefusesNewerDatabase(t *testing.T) {
	d, _ := openTemp(t)
	ctx := context.Background()
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", latestVersion(t)+1); err != nil {
		t.Fatal(err)
	}

	err := d.Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("err = %v, want newer-version error", err)
	}
}

func TestMigrateMovesInviteNextToStudents(t *testing.T) {
	d, _ := openTemp(t)
	ctx := context.Background()
	provider, err := goose.NewProvider(goose.DialectSQLite3, d.DB.DB, migrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{
		"INSERT INTO groups (id, name) VALUES (1, 'G')",
		"INSERT INTO students (id, first_name, last_name, email) VALUES (1, 'A', 'X', 'a@example.com'), (2, 'B', 'X', 'b@example.com')",
		"INSERT INTO student_groups (student_id, group_id, invite_next_at) VALUES (1, 1, '2026-01-01 00:00:00'), (2, 1, NULL)",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := provider.UpTo(ctx, 3); err != nil {
		t.Fatal(err)
	}

	var a, b *string
	if err := d.QueryRow("SELECT (SELECT invite_next_at FROM students WHERE id = 1), (SELECT invite_next_at FROM students WHERE id = 2)").Scan(&a, &b); err != nil {
		t.Fatal(err)
	}
	if a == nil || *a != "2026-01-01 00:00:00" || b != nil {
		t.Fatalf("students.invite_next_at = %v, %v; want the membership's override copied, NULL kept", a, b)
	}

	// Down puts it back on the membership.
	if _, err := provider.DownTo(ctx, 2); err != nil {
		t.Fatal(err)
	}

	if err := d.QueryRow("SELECT invite_next_at FROM student_groups WHERE student_id = 1").Scan(&a); err != nil || a == nil || *a != "2026-01-01 00:00:00" {
		t.Fatalf("after down, student_groups.invite_next_at = %v (%v)", a, err)
	}
}

func TestMigrateInvitationStatuses(t *testing.T) {
	d, _ := openTemp(t)
	ctx := context.Background()
	provider, err := goose.NewProvider(goose.DialectSQLite3, d.DB.DB, migrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 4); err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{
		"INSERT INTO timetables (id, name) VALUES (1, 'T')",
		"INSERT INTO timeslots (id, timetable_id, start_time) VALUES (1, 1, '18:00')",
		"INSERT INTO training_sessions (id, date, timetable_id) VALUES (1, '2030-01-07', 1)",
		"INSERT INTO instructors (id, first_name, last_name, email) VALUES (1, 'I', 'X', 'i@example.com')",
		"INSERT INTO session_slots (id, session_id, instructor_id) VALUES (1, 1, 1)",
		"INSERT INTO students (id, first_name, last_name, email) VALUES (1, 'A', 'X', 'a@example.com')",
		"INSERT INTO invitations (id, session_id, student_id, timeslot_id, slot_id, token, status, email_sent) VALUES (7, 1, 1, 1, 1, 'tok', 'invited', 1)",
		"INSERT INTO invitations (id, session_id, student_id, timeslot_id, slot_id, token, status, email_sent) VALUES (8, 1, 1, 1, 1, 'tok8', 'admin_cancelled', 1)",
		"INSERT INTO notifications (type, invitation_id, session_id, session_date) VALUES ('invitation_confirmed', 7, 1, '2030-01-07')",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := provider.UpTo(ctx, 5); err != nil {
		t.Fatal(err)
	}

	// The rows survive the rebuild, notifications included, and the new statuses are allowed.
	for _, st := range []string{"sending", "email_failed"} {
		if _, err := d.Exec("UPDATE invitations SET status = ? WHERE id = 7", st); err != nil {
			t.Fatalf("%s refused: %v", st, err)
		}
	}

	if _, err := d.Exec("SELECT email_sent FROM invitations"); err == nil {
		t.Fatal("email_sent still exists")
	}

	var status string
	if err := d.QueryRow("SELECT status FROM invitations WHERE id = 8").Scan(&status); err != nil || status != "withdrawn" {
		t.Fatalf("admin_cancelled became %q (%v), want withdrawn", status, err)
	}
	if _, err := d.Exec("UPDATE invitations SET status = 'admin_cancelled' WHERE id = 8"); err == nil {
		t.Fatal("admin_cancelled still allowed")
	}

	var notifications int
	if err := d.QueryRow("SELECT COUNT(*) FROM notifications WHERE invitation_id = 7").Scan(&notifications); err != nil || notifications != 1 {
		t.Fatalf("%d notifications for the invitation (%v), want 1", notifications, err)
	}

	// Foreign keys are enforced again.
	if _, err := d.Exec("INSERT INTO invitations (session_id, student_id, timeslot_id, slot_id, token) VALUES (99, 1, 1, 1, 'x')"); err == nil {
		t.Fatal("invitation for a missing session accepted: foreign keys are off")
	}

	// Down turns email_failed back into invited (unsent), and withdrawn into admin_cancelled.
	if _, err := provider.DownTo(ctx, 4); err != nil {
		t.Fatal(err)
	}

	var sent int
	if err := d.QueryRow("SELECT status, email_sent FROM invitations WHERE id = 7").Scan(&status, &sent); err != nil || status != "invited" || sent != 0 {
		t.Fatalf("after down, status = %q, email_sent = %d (%v); want invited, 0", status, sent, err)
	}
	if err := d.QueryRow("SELECT status, email_sent FROM invitations WHERE id = 8").Scan(&status, &sent); err != nil || status != "admin_cancelled" || sent != 1 {
		t.Fatalf("after down, withdrawn invitation = %q, email_sent = %d (%v); want admin_cancelled, 1", status, sent, err)
	}
	if err := d.QueryRow("SELECT COUNT(*) FROM notifications WHERE invitation_id = 7").Scan(&notifications); err != nil || notifications != 1 {
		t.Fatalf("after down, %d notifications for the invitation (%v), want 1", notifications, err)
	}
}
