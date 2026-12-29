package db_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db/dbtest"
)

func openWithTable(t *testing.T) *db.DB {
	t.Helper()
	d := dbtest.Empty(t)
	if _, err := d.Exec(`
		CREATE TABLE things (
			id BIGINT PRIMARY KEY, name VARCHAR(20), score DOUBLE, data BLOB, parent BIGINT,
			FOREIGN KEY (parent) REFERENCES things (id)
		) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci`); err != nil {
		t.Fatal(err)
	}

	return d
}

type thing struct {
	ID   int64   `db:"id"`
	Name *string `db:"name"`
	Rank int     `db:"-"` // not a column
}

func TestMany(t *testing.T) {
	d := openWithTable(t)
	d.Exec("INSERT INTO things (id, name) VALUES (1, 'a'), (2, NULL)")

	// Columns are matched by name, in any order.
	rows, err := db.Many[thing](d, "SELECT name, id FROM things ORDER BY id")
	if err != nil || len(rows) != 2 || rows[0].ID != 1 || *rows[0].Name != "a" || rows[1].Name != nil {
		t.Fatalf("Many = %+v, %v", rows, err)
	}

	empty, err := db.Many[thing](d, "SELECT id, name FROM things WHERE id = 99")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty result = %#v, %v; want a non-nil empty slice (JSON [])", empty, err)
	}

	ids, err := db.Many[int64](d, "SELECT id FROM things ORDER BY id")
	if err != nil || len(ids) != 2 || ids[1] != 2 {
		t.Fatalf("Many[int64] = %v, %v", ids, err)
	}

	if _, err := db.Many[thing](d, "SELECT * FROM missing"); err == nil {
		t.Fatal("query error not returned")
	}

	if _, err := db.Many[thing](d, "SELECT id, name, score FROM things"); err == nil {
		t.Fatal("column without a struct field not reported")
	}
}

func TestOne(t *testing.T) {
	d := openWithTable(t)
	d.Exec("INSERT INTO things (id, name) VALUES (1, 'a'), (2, 'b')")
	th, found, err := db.One[thing](d, "SELECT id, name FROM things ORDER BY id")
	if err != nil || !found || th.ID != 1 {
		t.Fatalf("One = %+v, %v, %v", th, found, err)
	}

	_, found, err = db.One[thing](d, "SELECT id, name FROM things WHERE id = 3")
	if err != nil || found {
		t.Fatalf("One without rows: found %v, err %v", found, err)
	}

	if _, found, err := db.One[thing](d, "SELECT nope"); err == nil || found {
		t.Fatalf("query error: found %v, err %v", found, err)
	}
}

func TestGet(t *testing.T) {
	d := openWithTable(t)
	th, err := db.Get[thing](d, "INSERT INTO things (id, name) VALUES (1, 'a') RETURNING id, name")
	if err != nil || th.ID != 1 || *th.Name != "a" {
		t.Fatalf("Get = %+v, %v", th, err)
	}

	// Unlike One, a missing row is an error.
	if _, err := db.Get[thing](d, "DELETE FROM things WHERE id = 2 RETURNING id, name"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Get without rows: err %v, want sql.ErrNoRows", err)
	}

	if _, err := db.Get[thing](d, "SELECT nope"); err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("query error: err %v", err)
	}
}

func TestSettingFallsBack(t *testing.T) {
	d := dbtest.Empty(t)
	if got := db.Setting(d, "x", "def"); got != "def" { // no settings table at all
		t.Fatalf("got %q", got)
	}

	d.Exec("CREATE TABLE settings (name VARCHAR(100) PRIMARY KEY, value TEXT NOT NULL)")
	d.Exec("INSERT INTO settings VALUES ('set', 'v'), ('empty', '')")
	for key, want := range map[string]string{"set": "v", "empty": "def", "missing": "def"} {
		if got := db.Setting(d, key, "def"); got != want {
			t.Errorf("Setting(%s) = %q, want %q", key, got, want)
		}
	}
}

func TestInTx(t *testing.T) {
	d := openWithTable(t)
	count := func() int {
		var n int
		d.QueryRow("SELECT COUNT(*) FROM things").Scan(&n)
		return n
	}

	if err := d.InTx(func(tx *sqlx.Tx) error {
		_, err := tx.Exec("INSERT INTO things (id) VALUES (1)")
		return err
	}); err != nil || count() != 1 {
		t.Fatalf("commit: err %v, count %d", err, count())
	}

	boom := errors.New("boom")
	if err := d.InTx(func(tx *sqlx.Tx) error {
		tx.Exec("INSERT INTO things (id) VALUES (2)")
		return boom
	}); !errors.Is(err, boom) || count() != 1 {
		t.Fatalf("rollback on error: err %v, count %d", err, count())
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic not re-raised")
			}
		}()

		d.InTx(func(tx *sqlx.Tx) error {
			tx.Exec("INSERT INTO things (id) VALUES (3)")
			panic("oops")
		})
	}()

	if count() != 1 {
		t.Fatalf("panic did not roll back: count %d", count())
	}
}

// Open sets up every connection the way the queries expect.
func TestOpenSessionSettings(t *testing.T) {
	d := openWithTable(t)
	d.SetMaxOpenConns(1) // check one connection's settings

	var tz string
	if err := d.QueryRow("SELECT @@session.time_zone").Scan(&tz); err != nil || tz != "+00:00" {
		t.Errorf("time_zone = %q (%v), want +00:00", tz, err)
	}

	// Literals compare like the columns: case-insensitive, accent-sensitive.
	var caseless, accentless int
	if err := d.QueryRow("SELECT 'a' = 'A', 'José' = 'Jose'").Scan(&caseless, &accentless); err != nil || caseless != 1 || accentless != 0 {
		t.Errorf("'a' = 'A' is %d, 'José' = 'Jose' is %d (%v); want 1, 0", caseless, accentless, err)
	}

	// RowsAffected counts matched rows, so an update that changes nothing still finds its row.
	d.Exec("INSERT INTO things (id, name) VALUES (1, 'a')")
	res, err := d.Exec("UPDATE things SET name = 'a' WHERE id = 1")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Errorf("RowsAffected for an unchanged row = %d, want 1", n)
	}

	// Strict mode: a value that doesn't fit fails instead of being truncated.
	if _, err := d.Exec("INSERT INTO things (id, name) VALUES (2, ?)", "a name that is far too long"); err == nil {
		t.Error("over-long value accepted")
	}

	if _, err := d.Exec("INSERT INTO things (id, parent) VALUES (3, 42)"); err == nil {
		t.Error("foreign keys are not enforced")
	}
}

func TestOpenFailsWithoutServer(t *testing.T) {
	if d, err := db.Open("u:p@tcp(127.0.0.1:1)/x?timeout=1s"); err == nil {
		d.Close()
		t.Fatal("Open succeeded without a server")
	}
}

func TestCheckSchema(t *testing.T) {
	if err := dbtest.Empty(t).CheckSchema(t.Context()); err == nil || !strings.Contains(err.Error(), "run the migrations first") {
		t.Fatalf("empty database: err = %v, want run-the-migrations error", err)
	}

	d := dbtest.Migrated(t)
	if err := d.CheckSchema(t.Context()); err != nil {
		t.Fatalf("migrated database: %v", err)
	}

	// Apps are deployed in lockstep, so a newer database means this build is out of date.
	if _, err := d.Exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES (999, 1)"); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckSchema(t.Context()); err == nil || !strings.Contains(err.Error(), "migrated for a newer version") {
		t.Fatalf("newer database: err = %v, want newer-version error", err)
	}
}
