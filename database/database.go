// Package database holds the schema of every app's database on the shared MariaDB server, as
// goose migrations in migrations/<app>, and the session settings every connection uses.
//
// The migrations run separately from the apps, while they are stopped for a deploy, with an
// administrator's account (cmd/migrate). An app only checks on startup that its database is
// at exactly the version it was built with (Latest, Version), so its own database user needs
// no right to change the schema.
package database

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"
)

// Migrations are goose SQL files named NNNNN_description.sql, one folder per app database.
// Never edit one after it has been released: databases that already ran it will not run it
// again.
//
//go:embed migrations
var embedded embed.FS

// Config parses a DSN and adds the session settings every connection must use:
//   - RowsAffected counts the rows a WHERE matched, not only those whose values changed, so
//     an update that changes nothing still finds its row;
//   - timestamps are UTC, whatever the server's time zone;
//   - string literals compare like the columns (case-insensitive, accent-sensitive);
//   - strict mode, so bad values fail instead of being truncated.
//
// DATETIME and DATE columns then scan as strings, "2006-01-02 15:04:05" and "2006-01-02".
func Config(dsn string) (*mysql.Config, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}

	cfg.ClientFoundRows = true
	cfg.ParseTime = false
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}

	cfg.Params["time_zone"] = "'+00:00'"
	cfg.Params["collation_connection"] = "utf8mb4_uca1400_as_ci"
	cfg.Params["sql_mode"] = "'STRICT_TRANS_TABLES,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION'"
	return cfg, nil
}

// Apps lists the apps that have a database, by the name of their database.
func Apps() []string {
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		panic(err)
	}

	var apps []string
	for _, e := range entries {
		if e.IsDir() {
			apps = append(apps, e.Name())
		}
	}

	return apps
}

func migrations(app string) (fs.FS, error) {
	if !slices.Contains(Apps(), app) {
		return nil, fmt.Errorf("no migrations for a database %q", app)
	}

	return fs.Sub(embedded, "migrations/"+app)
}

// Latest returns the newest migration of the app's database.
func Latest(app string) (int64, error) {
	fsys, err := migrations(app)
	if err != nil {
		return 0, err
	}

	files, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return 0, err
	}

	var latest int64
	for _, f := range files {
		number, _, _ := strings.Cut(f, "_")
		v, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("migration %s/%s has no version number", app, f)
		}

		latest = max(latest, v)
	}

	return latest, nil
}

// Version returns the newest migration applied to the database conn uses, 0 if none.
func Version(ctx context.Context, conn *sql.DB) (int64, error) {
	var tracked bool
	err := conn.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM information_schema.tables
			WHERE table_schema = DATABASE() AND table_name = 'goose_db_version')`).Scan(&tracked)
	if err != nil || !tracked {
		return 0, err
	}

	var v int64
	err = conn.QueryRowContext(ctx, "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied = 1").Scan(&v)
	return v, err
}

// Migrate brings the database conn uses up to the newest migration of app, and returns what
// it applied. It refuses a database that has tables but no migration history, such as another
// app's, and one that a newer build has migrated.
//
// MariaDB commits each schema change on its own, so a migration that fails halfway stays half
// applied: back up the database before migrating it.
func Migrate(ctx context.Context, conn *sql.DB, app string) ([]string, error) {
	fsys, err := migrations(app)
	if err != nil {
		return nil, err
	}

	current, err := Version(ctx, conn)
	if err != nil {
		return nil, err
	}

	target, err := Latest(app)
	if err != nil {
		return nil, err
	}

	if current > target {
		return nil, fmt.Errorf("database is at migration %d but this build only knows up to %d: it was migrated by a newer version", current, target)
	}

	if current == target {
		return nil, nil
	}

	if current == 0 {
		var tables int
		err := conn.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM information_schema.tables
			WHERE table_schema = DATABASE() AND table_name != 'goose_db_version'`).Scan(&tables)
		if err != nil {
			return nil, err
		}
		if tables > 0 {
			return nil, fmt.Errorf("database has tables but no migration history: it is not the %s database", app)
		}
	}

	provider, err := goose.NewProvider(goose.DialectMySQL, conn, fsys)
	if err != nil {
		return nil, err
	}

	results, err := provider.Up(ctx)
	applied := make([]string, len(results))
	for i, r := range results {
		applied[i] = r.String()
	}

	return applied, err
}
