// Command migrate creates the app databases on the shared MariaDB server, if they don't exist
// yet, and brings each up to its newest migration. Run it before deploying a new version of
// an app. It connects with MIGRATE_DSN, an account that may create databases and change
// their schema.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/jrobijn/instruction-session-scheduler/database"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	only := flag.String("app", "", "migrate only this app's database: "+strings.Join(database.Apps(), ", ")+" (default: all)")
	into := flag.String("database", "", "with -app: the database to migrate, if it isn't named like the app (such as a copy for a rehearsal)")
	flag.Parse()
	dsn := os.Getenv("MIGRATE_DSN")
	if dsn == "" {
		return errors.New("MIGRATE_DSN is not set: an administrator of the MariaDB server, as user:password@tcp(host:3306)/")
	}

	apps := database.Apps()
	if *only != "" {
		if !slices.Contains(apps, *only) {
			return fmt.Errorf("no database %q; there are: %s", *only, strings.Join(apps, ", "))
		}

		apps = []string{*only}
	}

	if *into != "" && *only == "" {
		return errors.New("-database needs -app")
	}

	cfg, err := database.Config(dsn)
	if err != nil {
		return fmt.Errorf("MIGRATE_DSN: %w", err)
	}

	ctx := context.Background()
	for _, app := range apps {
		name := app
		if *into != "" {
			name = *into
		}

		cfg.DBName = ""
		if err := create(ctx, cfg.FormatDSN(), name); err != nil {
			return fmt.Errorf("create database %s on %s: %w", name, cfg.Addr, err)
		}

		cfg.DBName = name
		if err := migrate(ctx, cfg.FormatDSN(), app, name); err != nil {
			return fmt.Errorf("migrate database %s on %s: %w", name, cfg.Addr, err)
		}
	}

	return nil
}

// create creates a database with the suite's character set and collation.
func create(ctx context.Context, dsn, name string) error {
	server, err := sql.Open("mysql", dsn)
	if err != nil {
		return err
	}
	defer server.Close()

	_, err = server.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS `"+strings.ReplaceAll(name, "`", "``")+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_uca1400_as_ci")
	return err
}

// migrate applies app's migrations to the database named name.
func migrate(ctx context.Context, dsn, app, name string) error {
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		return err
	}
	defer conn.Close()

	applied, err := database.Migrate(ctx, conn, app)
	for _, a := range applied {
		log.Printf("migrate: %s: %s", name, a)
	}

	if err != nil {
		return err
	}

	version, err := database.Version(ctx, conn)
	if err != nil {
		return err
	}

	log.Printf("migrate: %s is at %s migration %d", name, app, version)
	return nil
}
