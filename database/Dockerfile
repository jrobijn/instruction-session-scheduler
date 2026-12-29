# The migrate command: creates the app databases and applies their migrations, then exits.
# Build from the repository root, which holds go.mod:
#
#   docker build -f database/Dockerfile -t club-migrate .
#   docker run --rm -e MIGRATE_DSN='root:<password>@tcp(<host>:3306)/' club-migrate

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY database/ ./database/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./database/cmd/migrate

FROM alpine:3.22
COPY --from=build /out/migrate /migrate
ENTRYPOINT ["/migrate"]
