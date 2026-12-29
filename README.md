# Club apps

Applications for the club's day-to-day operations.

| App | What it does |
|-----|--------------|
| [Instruction Session Scheduler](apps/scheduler/README.md) | Schedules instruction sessions: students, instructors, groups, timetables, and invitations by email |

## Layout

```
go.mod, go.sum          one Go module for every backend
docker-compose.yml      the production deployment: MariaDB, the migrations and the apps
docker-compose.dev.yml  MariaDB for development and tests, with the migrations applied
.env.example            settings and passwords for docker-compose.yml
database/               every app's database schema (migrations) and the migrate command
internal/               Go packages shared between apps (httpx, sse, mariadbtest); not importable outside this module
apps/<app>/
  backend/              Go server: JSON API under /api; serves the built frontend in production
  frontend/             React + TypeScript + Vite
  Dockerfile            one image per app, built from the repository root
```

The apps share a MariaDB server, each with its own database. The schemas live in [`database/`](database/README.md): migrations run with their own command before apps are deployed, not by the apps. For development, `docker compose -f docker-compose.dev.yml up -d --build` starts MariaDB and migrates it; the Go tests need it too.

Go commands run from the repository root: `go build ./...`, `go test ./...`. Each frontend is its own npm project; run `npm` inside its folder.

Build an app's image from the root, for example:

```bash
docker build -f apps/scheduler/Dockerfile -t session-scheduler .
```

To deploy everything with Docker Compose, see [Deploying](database/README.md#deploying). Each app's README covers running it locally and its configuration.
