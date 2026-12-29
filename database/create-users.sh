#!/bin/bash
# Creates the apps' database users when the production MariaDB container starts with an empty
# volume. For an app added later, run its statements by hand (see README.md).
set -eu

mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" <<SQL
CREATE USER 'scheduler'@'%' IDENTIFIED BY '$SCHEDULER_DB_PASSWORD';
GRANT SELECT, INSERT, UPDATE, DELETE ON scheduler.* TO 'scheduler'@'%';
SQL
