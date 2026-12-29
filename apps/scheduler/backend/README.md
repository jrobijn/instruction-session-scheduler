# Backend

The Go HTTP server for the scheduler: the JSON API under `/api`, Server-Sent Events for live admin updates, invitation emails, expiry timers, and, in production, the built frontend.

Direct dependencies are kept small: the MariaDB driver [`go-sql-driver/mysql`](https://pkg.go.dev/github.com/go-sql-driver/mysql) (pure Go, so the server builds without a C toolchain), [`sqlx`](https://pkg.go.dev/github.com/jmoiron/sqlx) for query helpers, [`goose`](https://pkg.go.dev/github.com/pressly/goose/v3) for migrations, and [`google/uuid`](https://pkg.go.dev/github.com/google/uuid). Routing, JWT, SMTP, SSE and `.env` handling all use the standard library.

## Running

```bash
docker compose -f docker-compose.dev.yml up -d --build   # from the repository root: MariaDB, migrated, for development and tests
cd apps/scheduler/backend
cp .env.example .env     # then edit
go run .                 # http://localhost:3001
go test ./...            # this backend; from the repository root, ./... also tests the shared packages
```

Each test gets its own throwaway database on that MariaDB (see `internal/db/dbtest`). To use another server, set `TEST_DB_DSN` to a user that may create and drop databases.

The shared packages it uses (`httpx`, `sse`) are in [`internal/`](../../../internal) at the repository root.

The frontend dev server (`cd apps/scheduler/frontend && npm run dev`) proxies `/api` to it on port 3001, so the
browser sees a single origin in development just as in production.

Environment variables (read from `.env` if present; real environment variables win):

| Variable | Notes | Default |
|---|---|---|
| `PORT` | HTTP port | `3001` |
| `FRONTEND_URL` | Base URL for links in emails | `http://localhost:5173` |
| `ADMIN_PASSWORD` | Admin login password; the server refuses to start without it | *(required)* |
| `JWT_SECRET` | Signing key for the login cookie | `ADMIN_PASSWORD` |
| `DB_DSN` | MariaDB database, as `user:password@tcp(host:3306)/database`; required in production | the database of `docker-compose.dev.yml` |
| `PUBLIC_DIR` | Built frontend to serve | `public` |
| `APP_ENV=production` | Marks the login cookie `Secure` | — |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_SECURE`, `SMTP_USER`, `SMTP_PASS`, `SMTP_FROM` | Mail server; without `SMTP_HOST`/`SMTP_USER`, emails are only logged | port `587` |
| `EMAIL_PREVIEW_DIR` | Without SMTP: also save each email's HTML here | — |

## Email

- **TLS:** Go's default settings (TLS 1.2 or newer). With `SMTP_SECURE=true` the connection uses TLS from the start, otherwise STARTTLS.
- **Login:** AUTH PLAIN, and only over TLS.
- **Sending:** in the background, one email at a time over its own connection, so a batch of invitations never opens parallel connections to the club's mail server. Failures are logged; the request that triggered the email still succeeds. An invitation is `sending` until the mail server has accepted its email, then `invited`; its expiry period starts then. While sending it doesn't expire, but it can be answered (the email may arrive before the server hears it was accepted). A failed invitation email moves the invitation to `email_failed`, so the session page shows it and the admin can resend it. Once the server has accepted a message, an error on QUIT doesn't count as a failure. The queue lives in memory: on startup, invitations whose email the previous run never sent become `email_failed`. An invitation withdrawn while its email waits gets its withdrawal email once the invitation email has gone out, and none if it fails.

To see what the mail server negotiates without sending email, use `openssl` with your `SMTP_HOST` and `SMTP_PORT`:

```bash
openssl s_client -connect <SMTP_HOST>:<SMTP_PORT> -starttls smtp -brief   # STARTTLS
openssl s_client -connect <SMTP_HOST>:<SMTP_PORT> -brief                  # SMTP_SECURE=true
```

It prints the TLS version, cipher and certificate. Type `EHLO test` to see the offered AUTH methods, then `QUIT`. To test the login, send yourself an invitation.

## Database

The scheduler's database on the shared MariaDB server. Its schema and migrations live in [`database/`](../../../database/README.md) at the repository root, which also describes running them, users and permissions. The server doesn't migrate: on startup it checks that the database is at exactly the migration it was built with, and refuses to start if not. All apps are deployed together, from one commit.

Text compares case-insensitively and accent-sensitively, so emails and names are unique regardless of case; invitation tokens compare byte for byte. Timestamps are UTC. Every connection sets its time zone, collation and strict mode, and counts matched rather than changed rows (`database.Config`). Unique keys have names, which `isUniqueErr` matches.

## Layout

| Path | Contents |
|---|---|
| `main.go` | Startup and shutdown |
| `internal/server/` | Routes, one file per resource; `schedule.go` and `replacement.go` load data for and apply the decisions of `internal/scheduling`; `timing.go` and `timers.go` handle invitation expiry |
| `internal/scheduling/` | Who is invited to a session and in which timeslot: slot allocation, weighted group picks, buddy selection, timeslot matching, replacement picks (no I/O) |
| `internal/queue/` | Invite queue: loading members with their standing (`queue.sql`) and tie-breaking |
| `internal/email/` | Email templates (en/nl) and SMTP |
| `internal/db/` | Opening MariaDB, goose migrations, query helpers; `dbtest` gives tests a throwaway database |
| `internal/sqliteimport/` | The one-off import from SQLite (`-import-sqlite`, see the app README); remove it, with the SQLite driver, once production has switched over |
| `internal/auth/` | HS256 JWT |
| `internal/config/` | Environment and `.env` |

All request handlers except SSE streams, and the expiry timers, share one mutex, so a handler's statements never interleave with another's. Database code must not rely on that (see the go-backend skill). Run one server per database at a time: the expiry timers live in memory.