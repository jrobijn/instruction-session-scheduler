# Database

The schema of every app's database on the shared MariaDB server (12.3 LTS), and the `migrate` command that applies it.

Each app has its own database, named after the app (`scheduler`), with its own migrations in `migrations/<app>/`. The apps don't change the schema themselves: `migrate` runs separately, with an administrator's account, while the apps are stopped (see Deploying). On startup an app checks that its database is at exactly the migration it was built with, and refuses to start if not. Its own database user therefore needs no right to change the schema.

| Path | Contents |
|---|---|
| `migrations/<app>/` | Goose SQL migrations, `NNNNN_description.sql` |
| `database.go` | The `database` Go package: embeds the migrations, runs them, reports versions, and sets the session settings every connection uses (`Config`) |
| `cmd/migrate/` | The command |
| `Dockerfile` | The command's image |
| `backup.sh` | Dumps the databases, in the `backup` service of the production deployment |
| `create-users.sh` | Creates the apps' database users on the first start of the production MariaDB container |

## Running the migrations

`migrate` creates each app's database if it doesn't exist yet, then applies its new migrations. It connects with `MIGRATE_DSN`, an account that may create databases and change their schema, as `user:password@tcp(host:3306)/`.

```bash
docker build -f database/Dockerfile -t club-migrate .                     # from the repository root
docker run --rm -e MIGRATE_DSN='root:<password>@tcp(<host>:3306)/' club-migrate
docker run --rm -e MIGRATE_DSN='…' club-migrate -app scheduler            # one app's database
docker run --rm -e MIGRATE_DSN='…' club-migrate -app scheduler -database rehearsal   # into another database
```

In production, `docker-compose.yml` runs it on every start (see [Deploying](#deploying)). In development, `docker compose -f docker-compose.dev.yml up -d --build` at the repository root starts MariaDB and runs `migrate` against it. Run the command again after adding a migration. The Go tests migrate their own throwaway databases.

## Deploying

The apps are deployed in lockstep: all images are built from the same commit and replaced together, so no app ever runs against a schema from another commit. That makes a deploy a few seconds of downtime, and frees migrations from staying compatible with older versions.

`docker-compose.yml` at the repository root is the production deployment: MariaDB, `migrate` and the apps. Run the commands below in a checkout of the repository on the server.

### First start

```bash
cp .env.example .env && chmod 600 .env   # then fill it in
docker compose up -d --build
```

The first start creates the databases and their users. The data is in the Docker volume `club_mariadb-data`: it survives `docker compose down`, but `docker compose down -v` deletes it.

The apps speak plain HTTP, but in production their login cookie is only sent over HTTPS (or to localhost), so something in front of them has to provide HTTPS.

### Upgrading

```bash
git pull
docker compose build                     # while the old version keeps running
docker compose stop scheduler            # every app, but not mariadb
docker compose up -d                     # backs up, migrates, then starts the apps
```

Stop the apps first: anything they write between the backup and the migration is missing from the backup. If the backup fails, nothing is migrated and the apps don't start; `docker compose logs backup` says why. MariaDB commits every schema change on its own, so a migration that fails halfway stays half applied. The apps then don't start; `docker compose logs migrate` says why.

### Backups

The `backup` service writes a dump of every app's database to `backups/` in the checkout, named `<database>-<UTC time>.sql.gz`, and deletes dumps older than 30 days. It runs before the migrations on every `docker compose up -d`, and can run at any time while the apps run. For a nightly backup, add it to the crontab of a user who may use Docker:

```
0 3 * * * cd /path/to/checkout && docker compose run --rm backup
```

Copy the dumps to another machine as well: the volume and `backups/` are on the same server and lost together. They hold members' personal data, so only root can read them; keep the copies private too.

### Going back

An app refuses to start on a database at another migration than its own, so restore the backup along with the previous version. This loses every change made since the backup. After a failed migration, take the backup from before the first attempt: every retry backs up the half-migrated database again.

```bash
docker compose stop scheduler
git checkout <previous commit>
docker compose build
docker compose exec -T mariadb sh -c 'mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" -e "DROP DATABASE scheduler; CREATE DATABASE scheduler CHARACTER SET utf8mb4 COLLATE utf8mb4_uca1400_as_ci"'
sudo gunzip -c backups/<backup>.sql.gz | docker compose exec -T mariadb sh -c 'mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" scheduler'
docker compose up -d
```

Dropping the database first removes tables the newer version added. Users and grants are not part of it, and stay.

## Users and permissions

Database users and their passwords are not part of the migrations. `create-users.sh` creates them when the production MariaDB container first starts. For an app added later, or on another MariaDB server, an administrator creates them once:

```sql
CREATE USER 'scheduler'@'%' IDENTIFIED BY '<password>';
GRANT SELECT, INSERT, UPDATE, DELETE ON scheduler.* TO 'scheduler'@'%';
```

An app's user can read and write rows in its own database, and nothing else.

## Writing migrations

- Add a file with the next number to the app's folder, starting with `-- +goose Up`. Never edit a migration that has been released: databases that already ran it won't run it again.
- Keep migrations small: a failed one has to be repaired by hand or from the backup.
- Change the code that uses a table in the same commit, in every app: there are no older versions to stay compatible with.
- Create tables with `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci`: text compares case-insensitively and accent-sensitively.
- Name unique keys (`CONSTRAINT students_email UNIQUE (email)`): apps recognize a violation by that name.

## Data shared between apps

Each app owns its tables, and only that app writes to them: writes carry its rules (validation, history, notifications).

Other apps read through views the owning app publishes in its own database, in its migrations: `members.member_directory`, with only the columns other apps may see. The administrator grants the reading app's user `SELECT` on those views, not on the tables, along with the grants above (`GRANT SELECT ON members.member_directory TO 'scheduler'@'%'`). The database then enforces what each app can see, whatever bugs it has.

Reading apps query the views directly in their own SQL, and can join them with their own tables (`JOIN members.member_directory m ON m.id = s.member_id`). A change to a view updates every query that reads it in the same commit; each app's tests run against the migrated schema and catch a query that no longer fits. If several apps end up running the same query, move it into a shared package in `internal/` then.

There are no foreign keys between apps' databases; rows another app refers to are deactivated, not deleted. When an app needs another app to change something, that goes through the owning app; how is decided with the first such case.
