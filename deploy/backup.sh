#!/usr/bin/env bash
# Nightly backup: pg_dump (custom format) + the data directory, encrypted at rest,
# pruned to 14 days.
#
# Modes:
#   ./deploy/backup.sh                 take a backup now
#   ./deploy/backup.sh cron [HH:MM]    install/replace the daily cron entry (default 03:30)
#   ./deploy/backup.sh verify [FILE]   decrypt the newest (or FILE) dump in a throwaway
#                                      directory and run pg_restore --list on it
#
# Restore: see deploy/RESTORE.md. Run from cron on the host.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."

# Pick up POSTGRES_* and compose project vars from the deployment's .env.
if [ "${1:-}" = cron ]; then
  at="${2:-03:30}"
  script=$(realpath "$0")
  cronline="0 $at * * * $script >>$(dirname "$script")/backup.cron.log 2>&1"
  ( crontab -l 2>/dev/null | grep -v "$script" || true; echo "$cronline" ) | crontab -
  echo "cron: daily backup at $at installed ($cronline)"
  exit 0
fi
if [ -f .env ]; then set -a; . ./.env; set +a; fi
: "${BACKUP_DIR:=./backups}"

# --- passphrase -----------------------------------------------------------------
# Encryption is mandatory: the dumps carry provider keys, task credentials and
# session cookies. A missing/short passphrase file is generated once, 0600, then
# reused. Back the file up OFF-HOST — without it the archives are unreadable.
pass_file=${BACKUP_PASSPHRASE_FILE:-./deploy/backup.pass}
if [ ! -s "$pass_file" ]; then
  mkdir -p "$(dirname "$pass_file")"
  ( umask 077; openssl rand -base64 48 > "$pass_file" )
  echo "backup: generated passphrase $pass_file — copy it off-host now"
fi
chmod 600 "$pass_file"
[ "$(wc -c < "$pass_file")" -ge 32 ] || { echo "backup: passphrase file $pass_file is too short" >&2; exit 1; }

enc() {
  local f=$1
  openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt -pass "file:$pass_file" -in "$f" -out "$f.enc"
  rm -f "$f"
}
dec() {
  local f=$1 out=$2
  openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 -pass "file:$pass_file" -in "$f" -out "$out"
}
# Read a dump back inside the postgres container (pg_restore is not on the host) and
# list its table of contents. Used before encrypting and by the verify mode.
list_dump() {
  docker compose exec -T postgres pg_restore --list < "$1" > /dev/null
}

# --- verify mode ----------------------------------------------------------------
if [ "${1:-}" = verify ]; then
  dump=${2:-}
  [ -n "$dump" ] || dump=$(ls -t "$BACKUP_DIR"/db-*.dump.enc 2>/dev/null | head -1 || true)
  [ -n "$dump" ] || { echo "verify: no db-*.dump.enc in $BACKUP_DIR" >&2; exit 1; }
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  case "$dump" in
    *.enc) dec "$dump" "$tmp/dump" ;;
    *) cp "$dump" "$tmp/dump" ;;
  esac
  list_dump "$tmp/dump"
  echo "verify OK: $dump ($(wc -c < "$tmp/dump") bytes, pg_restore --list succeeded)"
  exit 0
fi

# --- backup ---------------------------------------------------------------------
mkdir -p "$BACKUP_DIR"
ts=$(date -u +%Y%m%dT%H%M%SZ)

if ! docker compose ps --status running --services 2>/dev/null | grep -qx postgres; then
  echo "backup $ts: postgres service is not running; skipping" >&2
  exit 1
fi

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

docker compose exec -T postgres pg_dump -U "${POSTGRES_USER:-kudeta}" -Fc "${POSTGRES_DB:-kudeta}" \
  > "$stage/db-$ts.dump"
[ -s "$stage/db-$ts.dump" ] || { echo "backup: pg_dump produced an empty file" >&2; exit 1; }
list_dump "$stage/db-$ts.dump"

tar_data() {
  local out=$1
  # data/.opsec is root-owned 0700 (written by the container), so a plain user tar
  # skips it. Use sudo when it is available without a password; stream through gzip
  # so the archive itself stays user-owned.
  if sudo -n true 2>/dev/null; then
    sudo -n tar -c --ignore-failed-read --exclude='./backups' data | gzip -c > "$out"
  else
    tar -c --ignore-failed-read --exclude='./backups' data | gzip -c > "$out"
  fi
}

tar_data "$stage/data-$ts.tgz"

enc "$stage/db-$ts.dump"
enc "$stage/data-$ts.tgz"

# Belt and braces: the encrypted dump must decrypt and list before older copies go.
dec "$stage/db-$ts.dump.enc" "$stage/verify.dump"
list_dump "$stage/verify.dump"
rm -f "$stage/verify.dump"

mv "$stage/db-$ts.dump.enc" "$BACKUP_DIR/db-$ts.dump.enc"
mv "$stage/data-$ts.tgz.enc" "$BACKUP_DIR/data-$ts.tgz.enc"


# Keep 14 days of encrypted archives; also mop up plaintext left by older versions.
find "$BACKUP_DIR" -type f \
  \( -name '*.dump.enc' -o -name '*.tgz.enc' -o -name '*.dump' -o -name '*.tgz' \) \
  -mtime +14 -delete
echo "backup $ts: $(du -sh "$BACKUP_DIR"/*-"$ts".* | tr '\n' ' ')"
