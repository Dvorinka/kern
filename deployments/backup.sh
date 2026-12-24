#!/usr/bin/env bash
# backup.sh - consistent Postgres + blob + env backup for KERN.
#
# Companion to docs/backups.md. Dumps the database in custom format (so it
# restores with pg_restore), optionally snapshots the filesystem blob store,
# copies the env file holding KERN_SECRET_KEY / KERN_GITHUB_APP_PRIVATE_KEY_FILE
# (without which encrypted rows are unrecoverable), and prunes old archives.
#
# Env:
#   KERN_BACKUP_DIR              destination directory (default /var/backups/kern)
#   KERN_BACKUP_RETENTION_DAYS   age in days to keep archives (default 14)
#   KERN_DATABASE_URL            Postgres DSN dumped with local pg_dump
#   KERN_PG_CONTAINER            container to docker-exec pg_dump into when
#                                KERN_DATABASE_URL is unset (default kern-postgres-1)
#   KERN_PG_USER                 role inside KERN_PG_CONTAINER (default kern)
#   KERN_PG_DB                   database inside KERN_PG_CONTAINER (default kern)
#   KERN_BLOB_DIR                blob directory to tar (optional; skip S3)
#   KERN_ENV_FILE                env file to copy (optional; default /opt/kern/.env)
#
# Example cron entry (silence expected output, mail failures):
#   15 2 * * * root /opt/kern/deployments/backup.sh >/var/log/kern-backup.log 2>&1
#
# Exit codes: 0 success, 2 configuration/usage error, 1 dump/backup failure.
set -euo pipefail
umask 077

BACKUP_DIR="${KERN_BACKUP_DIR:-/var/backups/kern}"
RETENTION_DAYS="${KERN_BACKUP_RETENTION_DAYS:-14}"
STAMP="$(date -u +%Y%m%d-%H%M%S)"
DUMP_FILE="$BACKUP_DIR/kern-$STAMP.dump"
TMP_DUMP="$DUMP_FILE.tmp"

case "$RETENTION_DAYS" in
	''|*[!0-9]*)
		echo "backup: KERN_BACKUP_RETENTION_DAYS must be a non-negative integer" >&2
		exit 2
		;;
esac

if ! command -v docker >/dev/null 2>&1 && ! command -v pg_dump >/dev/null 2>&1; then
	echo "backup: neither docker nor pg_dump is available" >&2
	exit 2
fi

mkdir -p "$BACKUP_DIR"
chmod 700 "$BACKUP_DIR" || true

cleanup() {
	rm -f "$TMP_DUMP"
}
trap cleanup EXIT

echo "backup: dumping Postgres to $DUMP_FILE"
if [[ -n "${KERN_DATABASE_URL:-}" ]]; then
	if ! command -v pg_dump >/dev/null 2>&1; then
		echo "backup: KERN_DATABASE_URL is set but pg_dump is not installed" >&2
		exit 2
	fi
	pg_dump --format=custom --no-owner --no-privileges \
		--file="$TMP_DUMP" "$KERN_DATABASE_URL"
else
	PG_CONTAINER="${KERN_PG_CONTAINER:-kern-postgres-1}"
	PG_USER="${KERN_PG_USER:-kern}"
	PG_DB="${KERN_PG_DB:-kern}"
	docker exec "$PG_CONTAINER" pg_dump -U "$PG_USER" -Fc --no-owner --no-privileges "$PG_DB" >"$TMP_DUMP"
fi
if [[ ! -s "$TMP_DUMP" ]]; then
	echo "backup: dump is empty; refusing to publish it" >&2
	exit 1
fi
mv "$TMP_DUMP" "$DUMP_FILE"
echo "backup: wrote $(wc -c <"$DUMP_FILE") bytes to $DUMP_FILE"

if [[ -n "${KERN_BLOB_DIR:-}" ]]; then
	if [[ ! -d "$KERN_BLOB_DIR" ]]; then
		echo "backup: KERN_BLOB_DIR=$KERN_BLOB_DIR is not a directory" >&2
		exit 1
	fi
	BLOB_FILE="$BACKUP_DIR/blobs-$STAMP.tar.gz"
	BLOB_PARENT="$(dirname "$KERN_BLOB_DIR")"
	BLOB_BASE="$(basename "$KERN_BLOB_DIR")"
	echo "backup: archiving blobs from $KERN_BLOB_DIR to $BLOB_FILE"
	tar -C "$BLOB_PARENT" -czf "$BLOB_FILE.tmp" "$BLOB_BASE"
	mv "$BLOB_FILE.tmp" "$BLOB_FILE"
	echo "backup: wrote $(wc -c <"$BLOB_FILE") bytes to $BLOB_FILE"
fi

ENV_SOURCE="${KERN_ENV_FILE:-/opt/kern/.env}"
if [[ -n "${KERN_ENV_FILE:-}" || -f "$ENV_SOURCE" ]]; then
	if [[ ! -r "$ENV_SOURCE" ]]; then
		echo "backup: env file $ENV_SOURCE is not readable" >&2
		exit 1
	fi
	ENV_FILE="$BACKUP_DIR/env-$STAMP"
	cp "$ENV_SOURCE" "$ENV_FILE"
	chmod 600 "$ENV_FILE"
	echo "backup: copied env file to $ENV_FILE"
fi

echo "backup: pruning archives older than $RETENTION_DAYS days"
find "$BACKUP_DIR" -maxdepth 1 -type f -name 'kern-*.dump' -mtime "+$RETENTION_DAYS" -delete
find "$BACKUP_DIR" -maxdepth 1 -type f -name 'blobs-*.tar.gz' -mtime "+$RETENTION_DAYS" -delete
find "$BACKUP_DIR" -maxdepth 1 -type f -name 'env-*' -mtime "+$RETENTION_DAYS" -delete

echo "backup: complete"
