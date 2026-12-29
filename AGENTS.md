# Agent instructions

## Project facts

- This repository is a monorepo for a suite of club apps. Each app lives in `apps/<app>/` (now only `apps/scheduler/`); Go code shared between apps lives in `internal/` at the root, and one Go module (`go.mod` at the root) covers all of it. Run Go commands from the root (`go test ./...`). The apps share a MariaDB server, one database per app. Every app's schema lives in `database/migrations/<app>/`, applied by the `database/cmd/migrate` command before apps are deployed; apps never change the schema, they only check its version on startup. An app reads another app's data only through views that app publishes, which its database user may only `SELECT`, and never writes another app's tables (see `database/README.md`). For development and tests, `docker compose -f docker-compose.dev.yml up -d --build` at the root starts MariaDB and migrates it; `docker-compose.yml` is the production deployment, so a new app or setting goes in there and in `.env.example`.
- An app's `frontend/` and `backend/` ship together in one Docker image (the backend serves the built frontend), built from the repository root with `-f apps/<app>/Dockerfile`. When an API changes, update the frontend in the same change and don't keep code paths for responses only an older backend sends.
- The apps are deployed in lockstep, as a modular monolith: every deploy builds all images from the same commit, stops all apps, migrates, and starts them all. Apps never run against a schema from another commit, so a change to a table or a shared package updates every app that uses it in the same change, with no compatibility code for older versions. Keep the boundaries anyway: each app owns its tables, and other apps read only its views.
- No reverse proxy sits in front of the backend servers: they face clients directly, so they must enforce body limits, timeouts and similar safeguards themselves.

## Skills

Project skills live in `.agents/skills/` (`.claude/skills` is a symlink to it).

- Before any UI work in a frontend (React pages, components, CSS), load the `frontend-design` skill.
- Before writing, refactoring or reviewing Go code in a backend, load the `go-backend` skill.
