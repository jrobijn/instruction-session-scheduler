#!/bin/bash
# Dumps every app's database to /backups, one compressed file each, and deletes dumps older
# than 30 days. Runs in the backup service of docker-compose.yml.
set -euo pipefail
umask 077

export MYSQL_PWD="$MARIADB_ROOT_PASSWORD"
time=$(date -u +%Y-%m-%d-%H%M%S)

databases=$(mariadb -hmariadb -uroot -N -e "
  SELECT schema_name FROM information_schema.schemata
  WHERE schema_name NOT IN ('information_schema', 'performance_schema', 'mysql', 'sys')")

for db in $databases; do
  file=/backups/$db-$time.sql.gz
  # Under a temporary name until it is complete, so a failed dump never looks like a backup.
  mariadb-dump -hmariadb -uroot --single-transaction "$db" | gzip > "$file.tmp"
  mv "$file.tmp" "$file"
  echo "backup: $db: $(basename "$file") ($(stat -c %s "$file") bytes)"
done

find /backups -maxdepth 1 -name '*.sql.gz' -mtime +30 -print -delete
find /backups -maxdepth 1 -name '*.sql.gz.tmp' -mtime +1 -delete
