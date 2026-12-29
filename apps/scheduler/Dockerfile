# Port 3000, frontend served from the same origin. Set DB_DSN to the MariaDB database.
# Build from the repository root, which holds go.mod, the shared Go packages in internal/ and the
# database schema in database/ (the server checks the schema version on startup):
#
#   docker build -f apps/scheduler/Dockerfile -t session-scheduler .

# Stage 1: Build frontend
FROM node:22-alpine AS frontend-build
WORKDIR /app/frontend
ENV NPM_CONFIG_UPDATE_NOTIFIER=false
COPY apps/scheduler/frontend/package.json apps/scheduler/frontend/package-lock.json* ./
RUN npm install
COPY apps/scheduler/frontend/ ./
RUN npm run build

# Stage 2: Build the Go backend (pure Go, so no cgo toolchain is needed)
FROM golang:1.26-alpine AS backend-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/ ./internal/
COPY database/ ./database/
COPY apps/scheduler/backend/ ./apps/scheduler/backend/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./apps/scheduler/backend

# Stage 3: Production image
FROM alpine:3.22
# CA certificates for SMTP over TLS; time zone data is embedded in the binary.
RUN apk add --no-cache ca-certificates
WORKDIR /app
COPY --from=backend-build /out/server ./server
COPY --from=frontend-build /app/frontend/dist ./public

ENV APP_ENV=production
ENV PORT=3000
ENV PUBLIC_DIR=/app/public

EXPOSE 3000

CMD ["./server"]
