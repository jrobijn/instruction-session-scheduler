// Package dbtest gives each test its own scheduler database, dropped when the test ends (see
// mariadbtest for the server it runs on).
package dbtest

import (
	"testing"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/database"
	"github.com/jrobijn/instruction-session-scheduler/internal/mariadbtest"
)

// Empty returns a connection to a new database without tables.
func Empty(t testing.TB) *db.DB {
	t.Helper()
	d, err := db.Open(mariadbtest.Database(t))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { d.Close() })
	return d
}

// Migrated returns a connection to a new database with the scheduler's current schema.
func Migrated(t testing.TB) *db.DB {
	t.Helper()
	d := Empty(t)
	if _, err := database.Migrate(t.Context(), d.DB.DB, "scheduler"); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}

	return d
}
