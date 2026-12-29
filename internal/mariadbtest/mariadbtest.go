// Package mariadbtest gives each test its own empty database on a MariaDB server, dropped
// when the test ends.
//
// Tests connect with TEST_DB_DSN, by default the root user of the docker-compose.dev.yml at
// the repository root (start it with `docker compose -f docker-compose.dev.yml up -d`). The user must be
// allowed to create and drop databases.
package mariadbtest

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"testing"

	"github.com/go-sql-driver/mysql"
)

const defaultDSN = "root:dev@tcp(127.0.0.1:3306)/"

// Database creates an empty database and returns a DSN for it, with the test server's user.
func Database(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("TEST_DB_DSN")
	if dsn == "" {
		dsn = defaultDSN
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("TEST_DB_DSN: %v", err)
	}

	server, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	if err := server.Ping(); err != nil {
		t.Fatalf("no MariaDB for tests at %s (start it with `docker compose -f docker-compose.dev.yml up -d` in the repository root, or set TEST_DB_DSN): %v", cfg.Addr, err)
	}

	suffix := make([]byte, 6)
	rand.Read(suffix)
	name := "test_" + hex.EncodeToString(suffix)
	if _, err := server.Exec("CREATE DATABASE " + name + " CHARACTER SET utf8mb4 COLLATE utf8mb4_uca1400_as_ci"); err != nil {
		t.Fatal(err)
	}

	// Registered first, so it runs after the cleanups that close the test's connections.
	t.Cleanup(func() {
		server, err := sql.Open("mysql", cfg.FormatDSN())
		if err != nil {
			t.Errorf("drop test database %s: %v", name, err)
			return
		}
		defer server.Close()

		if _, err := server.Exec("DROP DATABASE " + name); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})

	cfg.DBName = name
	return cfg.FormatDSN()
}
