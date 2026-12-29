// Command backend is the HTTP server of the instruction session scheduler.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	_ "time/tzdata" // club time zones must resolve even on minimal images

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/config"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/email"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/server"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/sqliteimport"
	"github.com/jrobijn/instruction-session-scheduler/database"
	"github.com/jrobijn/instruction-session-scheduler/internal/sse"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run holds the body of main so that its deferred cleanup still runs on failure, which
// log.Fatal in main would skip.
func run() error {
	importFrom := flag.String("import-sqlite", "", "copy the data of this SQLite database (from before MariaDB) into the empty MariaDB database, then exit")
	dryRun := flag.Bool("dry-run", false, "with -import-sqlite: check everything and report, but import nothing")
	flag.Parse()
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	// The DSN holds the password, so messages name the database by its name and server.
	where := "from DB_DSN"
	if c, err := database.Config(cfg.DBDSN); err == nil {
		where = fmt.Sprintf("%s on %s", c.DBName, c.Addr)
	}

	conn, err := db.Open(cfg.DBDSN)
	if err != nil {
		return fmt.Errorf("open database %s: %w", where, err)
	}
	defer conn.Close()

	if err := conn.CheckSchema(context.Background()); err != nil {
		return fmt.Errorf("database %s: %w", where, err)
	}

	if *importFrom != "" {
		return importSQLite(conn, *importFrom, where, *dryRun)
	}

	mailer := email.New(email.Config{
		Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Pass: cfg.SMTPPass, From: cfg.SMTPFrom,
		Secure: cfg.SMTPSecure, FrontendURL: cfg.FrontendURL, PreviewDir: cfg.EmailPreviewDir,
	})
	hub := sse.NewHub()
	app := server.New(cfg, conn, hub, mailer)
	app.Start()
	defer app.Stop()

	// There is no reverse proxy in front of the server, so it sets its own timeouts. No
	// WriteTimeout: it would cut off the long-lived SSE streams.
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	srv.RegisterOnShutdown(hub.Close)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listenErr := make(chan error, 1)
	go func() {
		log.Printf("server: listening on http://localhost:%s", cfg.Port)
		listenErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-listenErr:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
	}

	// Restore default signal handling so a second Ctrl+C kills a hanging shutdown.
	stop()
	log.Printf("server: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}

	return nil
}

// importSQLite runs the one-off import from SQLite and logs what it copied or why it didn't.
func importSQLite(conn *db.DB, path, where string, dryRun bool) error {
	report, err := sqliteimport.Run(context.Background(), path, conn, dryRun)
	for _, p := range report.Problems {
		log.Printf("import: %s", p)
	}

	if err != nil && !errors.Is(err, sqliteimport.ErrProblems) {
		return fmt.Errorf("import %s: %w", path, err)
	}

	total := 0
	for _, table := range slices.Sorted(maps.Keys(report.Rows)) {
		log.Printf("import: %s: %d rows", table, report.Rows[table])
		total += report.Rows[table]
	}

	switch {
	case err != nil:
		return fmt.Errorf("import %s: %d %w", path, len(report.Problems), err)
	case dryRun:
		log.Printf("import: dry run: %d rows from %s would be imported into %s; nothing was changed", total, path, where)
	default:
		log.Printf("import: imported %d rows from %s into %s", total, path, where)
	}

	return nil
}
