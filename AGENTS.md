# Agent instructions

## Project facts

- This repository is a monorepo for a suite of club apps. Each app lives in `apps/<app>/` (now only `apps/scheduler/`); Go code shared between apps lives in `internal/` at the root, and one Go module (`go.mod` at the root) covers all of it. Run Go commands from the root (`go test ./...`).
- An app's `frontend/` and `backend/` ship together in one Docker image (the backend serves the built frontend), built from the repository root with `-f apps/<app>/Dockerfile`. Each app has its own image and is deployed separately, so apps can run different versions at once: changes to tables or views another app reads must keep working for that app's deployed version. When an API changes, update the frontend in the same change and don't keep code paths for responses only an older backend sends.
- No reverse proxy sits in front of the backend servers: they face clients directly, so they must enforce body limits, timeouts and similar safeguards themselves.

## Skills

Project skills live in `.agents/skills/` (`.claude/skills` is a symlink to it).

- Before any UI work in a frontend (React pages, components, CSS), load the `frontend-design` skill.
- Before writing, refactoring or reviewing Go code in a backend, load the `go-backend` skill.
