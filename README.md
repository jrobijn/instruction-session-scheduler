# Club apps

Applications for the club's day-to-day operations.

| App | What it does |
|-----|--------------|
| [Instruction Session Scheduler](apps/scheduler/README.md) | Schedules instruction sessions: students, instructors, groups, timetables, and invitations by email |

## Layout

```
go.mod, go.sum      one Go module for every backend
internal/           Go packages shared between apps (httpx, sse); not importable outside this module
apps/<app>/
  backend/          Go server: JSON API under /api; serves the built frontend in production
  frontend/         React + TypeScript + Vite
  Dockerfile        one image per app, built from the repository root
```

Go commands run from the repository root: `go build ./...`, `go test ./...`. Each frontend is its own npm project; run `npm` inside its folder.

Build an app's image from the root, for example:

```bash
docker build -f apps/scheduler/Dockerfile -t session-scheduler .
```

Each app's README covers running it locally, its configuration and deployment.
