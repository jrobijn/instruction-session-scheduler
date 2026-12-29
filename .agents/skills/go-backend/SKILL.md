---
name: go-backend
description: Coding conventions for the Go backends. Use when writing, refactoring or reviewing Go code or tests in a backend, especially HTTP handlers and SQL queries.
---

# Go backend conventions

Backends are Go with few dependencies. Prefer the standard library and plain Go idioms.

Paths below (`internal/server`, `main.go`, …) are relative to the root of the backend you are working in, e.g. `apps/scheduler/backend/` (see [its README](../../../apps/scheduler/backend/README.md)). Examples name functions in the scheduler backend; follow the same pattern elsewhere.

All backends share one Go module, `go.mod` at the repository root. Code only an app uses stays in its own `internal/` (`apps/<app>/backend/internal/`), which Go keeps other apps from importing. Packages several apps use live in `internal/` at the repository root (`internal/httpx`, `internal/sse`, `internal/mariadbtest`): every app can import them, nothing outside this module can. They know nothing about any app and never import from `apps/`. Move code there when a second app needs it, not before.

Database schemas are not app code: every app's migrations live in `database/migrations/<app>/` (see `database/README.md`). Apps open connections with `database.Config` and check the schema version on startup; they never migrate. Tests get a throwaway migrated database (`dbtest.Migrated` in the scheduler).

## Go idioms over Express parity

The backend was ported from Express/TypeScript. Parity was a migration aid, not a requirement: the frontend and the stored data are the real contract. Before keeping a TS-era quirk (`value || null` → null, body-parser behaviour, Intl edge cases), check whether the frontend or stored data actually depends on it. If not, use the Go-native behaviour and update tests that only pinned TS parity.

## Helpers

- Don't add helpers that wrap one or two stdlib calls. Inline them so details such as an ignored error stay visible at the call site: `if n, _ := res.RowsAffected(); n == 0 {`, `s.mu.Lock()` / `defer s.mu.Unlock()`.
- Build the same thing the same way everywhere. If a value is built inline in several places (such as the `email.SessionParams` for the confirmation, cancellation and withdrawal emails), don't add a helper for just one or some of them: either keep them all inline, or move them all to one helper in a change of its own.
- A helper is justified when it:
  - holds real logic (`decode`, `isUniqueErr` in `internal/server/helpers.go`);
  - fixes a project-wide convention that would otherwise be repeated at every call site (`pathID`: base-10 int64 path ids);
  - enforces a safeguard (`decode`'s 1 MiB `http.MaxBytesReader`).
- Encapsulation is not an argument for a helper inside one package: unexported fields are already visible to the whole package.

## Handlers

1. Each handler parses `{id}` itself with `pathID` and writes every HTTP response itself. No `loadX(r)` / `requireX(r)` helpers that read the request.
2. Handlers load the full entity. Each resource whose full row is selected by id has one `getX(q, id) (X, bool, error)` with the canonical column list, even if it has a single caller, placed directly under the entity's struct. A shared full-list query is `getXs(q)`, placed right after `getX`. Reference: `getSession` in `internal/server/sessions.go`.
3. "Does the parent exist" checks stay inline: `db.One[int](q, "SELECT 1 FROM … WHERE id = ?", id)`. No exists helper.
4. A single write to the row itself needs no pre-check: detect not-found via `RowsAffected` or `RETURNING`.
5. Add other shared query functions or SELECT constants only when several callers must agree on rows, order or columns.

## Write ordering and errors

- Put every read that can fail before the first write. A 500 after a committed write misleads the user (e.g. it skips the confirmation email and shows an error for an action that succeeded).
- After the main write has committed, failures in side effects (broadcasts, notifications, "session full" checks) are logged with `log.Printf` and the handler carries on, like `broadcastSessionCounts`.

## Concurrency

- Database logic must be correct without a process-wide lock such as the scheduler's `s.mu`. That lock may still serialize handlers and guard in-memory state like timers, but don't count on it for database rules: every read-then-write must be atomic in the database itself. Prefer a constraint, then a conditional write (`UPDATE … WHERE status = 'invited'`, then check `RowsAffected`), then a locking read (`SELECT … FOR UPDATE`) inside the transaction. Older scheduler code still depends on `s.mu` and is being brought in line.
- Inside a transaction, query only through the transaction, never through the `*DB`.

## Logging

- Every log line starts with a lowercase prefix for the part of the server that wrote it. In the scheduler: `api:`, `invite:`, `timer:`, `notify:`, `email:`, `server:`, `sse:`, `httpx:`. Pick the prefix by what failed or changed, not by what triggered it. A new prefix goes in the Logs table of the README that documents the backend.
- Never log secrets. Invitation and discipline tokens stay out: the access log (`accessLog`) writes the route pattern and leaves out `{token}`. Quote values that come from the client (`strconv.Quote`) so they can't break a line or forge another one.
- Log a state change where it happens, so it is logged the same way whatever triggered it (request, timer, another change). Inside a txn, log it in `afterCommit`, so a rollback leaves no line. Include the IDs needed to find the rows (invitation, student, session). Reference: `expireInvitation`, `findAndInviteReplacement`.
- A goroutine the server starts itself (timer callbacks, background sends) recovers panics and logs them with `debug.Stack()`: no net/http sits above it, so a panic would end the process. Reference: `scheduleInvitationExpiry`.

## SQL

The database is MariaDB 12.3. Where it differs from what you might write by habit:

- No `UPDATE … RETURNING` (it arrives in 13.x; `INSERT` and `DELETE` have it). Update, check `RowsAffected` for not-found, then read the row with its `getX` in the same transaction.
- Concatenate with `CONCAT(a, ' ', b)`: `||` is OR. Timestamps come from `UTC_TIMESTAMP()`.
- No `INSERT OR IGNORE`, and don't use `INSERT IGNORE`, which also hides foreign key errors: write `ON DUPLICATE KEY UPDATE col = col`.
- A derived table needs an alias: `FROM (SELECT …) AS counts`.
- `READ` and `KEY` are reserved words; avoid them as column names.
- Name unique keys in the migrations (`CONSTRAINT students_email UNIQUE (email)`) and match violations with `isUniqueErr(err, "students_email")`.

- Never pass a WHERE clause or other SQL fragment as a function parameter.
- For a shared row shape, use a SELECT constant plus one small function per filter that appends a fixed WHERE: `selectInvitationDetails` + `invitationByID` / `invitationByToken` in `internal/server/invitations.go`.

## Server safeguards

No reverse proxy sits in front of the backend servers. Each must enforce body limits, timeouts (`ReadHeaderTimeout` in `main.go`) and similar protections itself. Keep them, and flag missing ones.

- The client IP is `r.RemoteAddr`. Ignore `X-Forwarded-For` and similar headers: without a proxy the client sets them.

## Fixed sets of values

A status, reason or kind with a fixed set of string values that Go code sets or compares gets a named string type with one constant per value, declared above the struct that owns it: `InvitationStatus` in `internal/server/invitations.go`, `Exclusion` in `internal/server/eligibility.go`. Fields, parameters and return values use the type, and code compares against the constants, never a literal.

- The constant's value is what is stored and sent, so JSON and SQL are unaffected.
- A value only passed through from SQL to JSON (such as `QueueOverride.Reason`) can stay a `string`.
- SQL text still spells values as literals (`status IN ('invited', 'confirmed')`); the type can't check those, so grep for the value when adding or renaming one.

## Comments

Keep comments short: the code says what happens, a comment says what the code can't.

- A doc comment is one or two sentences: what the function does and what a caller must know (preconditions, who sends broadcasts, the meaning of a zero value). Don't walk through its branches.
- Comment inside a function only to explain why: a non-obvious constraint, ordering or edge case ("Placing more students never frees room, so…"). Don't narrate what the next lines do.
- Explain a concept in one place, usually the package doc or the type that owns it, and don't restate it at each use. Use "see X" only when the reader really needs X.
- Leave out comments that restate the name (`// Buddies lists each student's buddies.`). Exported identifiers keep a short doc comment.
- Short struct fields take a trailing comment on the same line; no blank line between fields unless a field needs a full-line comment.

## Blank-line spacing

Separate distinct concerns with blank lines so it is clear where one check ends and the next begins.

- Blank line after each finished check block before the next concern: decode error vs field validation, one path param vs another, existence lookup, status checks.
- A call stays attached to its `if err != nil` and to direct follow-ups on its results (`if !found`, `if n, _ := res.RowsAffected()`, `isUniqueErr(err, …)` then `if err != nil`).
- Blank line after the closing `}` of an if/for/switch/func/type block, and before the final `httpx.OK…; return nil` when it follows a block.
- `defer x.Close()` stays glued to the open and its err check; blank line after the defer.
- Composite-literal closers (`})` of `httpx.OK(w, T{…})`, `params := T{…}`) are plain statements: no forced blank line.
- A block that computes a value stays glued to the `if`/`switch` that checks it (a loop building `out`, then `if len(out) …`).
- Blank line before a comment that introduces a new step. No blank lines at the start or end of a block.
- Tests: a run of assertions on one result is one paragraph. Blank lines go between action-and-assertion groups, and between checks of separate scenarios (different inputs to the same function).
