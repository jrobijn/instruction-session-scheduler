package database

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/jrobijn/instruction-session-scheduler/internal/mariadbtest"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	cfg, err := Config(mariadbtest.Database(t))
	if err != nil {
		t.Fatal(err)
	}

	conn, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestApps(t *testing.T) {
	if apps := Apps(); !slices.Contains(apps, "scheduler") {
		t.Fatalf("Apps = %v", apps)
	}

	if v, err := Latest("scheduler"); err != nil || v < 1 {
		t.Fatalf("Latest(scheduler) = %d, %v", v, err)
	}

	if _, err := Latest("nope"); err == nil {
		t.Fatal("Latest of an unknown database succeeded")
	}
}

// Every app's migrations apply to an empty database, and a second run has nothing to do.
func TestMigrateFreshDatabase(t *testing.T) {
	for _, app := range Apps() {
		conn := open(t)
		if v, err := Version(t.Context(), conn); err != nil || v != 0 {
			t.Fatalf("%s: version before migrating = %d, %v", app, v, err)
		}

		applied, err := Migrate(t.Context(), conn, app)
		if err != nil || len(applied) == 0 {
			t.Fatalf("%s: Migrate = %v, %v", app, applied, err)
		}

		latest, _ := Latest(app)
		if v, err := Version(t.Context(), conn); err != nil || v != latest {
			t.Fatalf("%s: version = %d (%v), want %d", app, v, err, latest)
		}

		if applied, err := Migrate(t.Context(), conn, app); err != nil || len(applied) != 0 {
			t.Fatalf("%s: second Migrate = %v, %v", app, applied, err)
		}
	}
}

func TestMigrateSchedulerSeedsSettings(t *testing.T) {
	conn := open(t)
	if _, err := Migrate(t.Context(), conn, "scheduler"); err != nil {
		t.Fatal(err)
	}

	var name string
	if err := conn.QueryRow("SELECT value FROM settings WHERE name = 'club_name'").Scan(&name); err != nil || name != "Sports Club" {
		t.Fatalf("club_name = %q (%v)", name, err)
	}
}

// A database with tables but no migration history belongs to something else, such as
// another app.
func TestMigrateRefusesForeignDatabase(t *testing.T) {
	conn := open(t)
	if _, err := conn.Exec("CREATE TABLE members (id BIGINT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}

	_, err := Migrate(t.Context(), conn, "scheduler")
	if err == nil || !strings.Contains(err.Error(), "not the scheduler database") {
		t.Fatalf("err = %v, want not-the-scheduler-database error", err)
	}
}

func TestMigrateRefusesNewerDatabase(t *testing.T) {
	conn := open(t)
	if _, err := Migrate(t.Context(), conn, "scheduler"); err != nil {
		t.Fatal(err)
	}

	latest, _ := Latest("scheduler")
	if _, err := conn.Exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", latest+1); err != nil {
		t.Fatal(err)
	}

	_, err := Migrate(t.Context(), conn, "scheduler")
	if err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("err = %v, want newer-version error", err)
	}
}
