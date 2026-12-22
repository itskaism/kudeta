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
  if ! [[ "$at" =~ ^([01]?[0-9]|2[0-3]):([0-5][0-9])$ ]]; then
    echo "cron: invalid time '$at' (expected HH:MM in 24-hour format, e.g. 03:30)" >&2
    exit 1
  fi
  script=$(realpath "$0")
  cronline="${at#*:} ${at%:*} * * * $script >>$(dirname "$script")/backup.cron.log 2>&1"
  ( crontab -l 2>/dev/null | grep -Fv "$script" || true; echo "$cronline" ) | crontab -
  echo "cron: daily backup at $at installed ($cronline)"
  exit 0
fi
if [ -f .env ]; then set -a; . ./.env; set +a; fi
: "${BACKUP_DIR:=./backups}"

# --- passphrase -----------------------------------------------------------------
# Encryption is mandatory: the dumps carry provider keys, task credentials and
# session cookies. A missing/short passphrase file is generated once, 0600, then
# reused. Back the file up OFF-HOST: without it the archives are unreadable.
pass_file=${BACKUP_PASSPHRASE_FILE:-./deploy/backup.pass}
if [ ! -s "$pass_file" ]; then
  mkdir -p "$(dirname "$pass_file")"
  ( umask 077; openssl rand -base64 48 > "$pass_file" )
  echo "backup: generated passphrase $pass_file - copy it off-host now"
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
secret_key_exists() {
  if [ -e data/secret.key ]; then
    return 0
  fi
  if sudo -n true 2>/dev/null && sudo -n test -e data/secret.key; then
    return 0
  fi
  return 1
}
listing_has_secret_key() {
  grep -Eq '^(\./)?data/secret\.key$' "$1"
}
verify_data_archive() {
  local archive=$1 out=$2
  local list="${out}.list"
  case "$archive" in
    *.enc) dec "$archive" "$out" ;;
    *) cp "$archive" "$out" ;;
  esac
  # Single tar listing verifies gzip/tar integrity and secret.key presence in one pass.
  tar -tzf "$out" > "$list"
  if [ -z "${KUDETA_SECRET_KEY:-}" ]; then
    if ! listing_has_secret_key "$list"; then
      echo "verify: $archive is missing data/secret.key (required when KUDETA_SECRET_KEY is unset)" >&2
      exit 1
    fi
  fi
  rm -f "$list"
}

# --- verify mode ----------------------------------------------------------------
if [ "${1:-}" = verify ]; then
  dump=${2:-}
  [ -n "$dump" ] || dump=$(ls -t "$BACKUP_DIR"/db-*.dump.enc 2>/dev/null | head -1 || true)
  [ -n "$dump" ] || { echo "verify: no db-*.dump.enc in $BACKUP_DIR" >&2; exit 1; }
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  case "$dump" in
    *.tgz.enc|*.tgz)
      verify_data_archive "$dump" "$tmp/data.tgz"
      echo "verify OK: $dump (tar listing succeeded)"
      exit 0
      ;;
    *.enc) dec "$dump" "$tmp/dump" ;;
    *) cp "$dump" "$tmp/dump" ;;
  esac
  list_dump "$tmp/dump"

  dump_dir=$(dirname "$dump")
  dump_base=$(basename "$dump")
  data_archive=""
  case "$dump_base" in
    db-*.dump.enc)
      ts_part=${dump_base#db-}
      ts_part=${ts_part%.dump.enc}
      if [ -f "$dump_dir/data-$ts_part.tgz.enc" ]; then
        data_archive="$dump_dir/data-$ts_part.tgz.enc"
      fi
      ;;
    db-*.dump)
      ts_part=${dump_base#db-}
      ts_part=${ts_part%.dump}
      if [ -f "$dump_dir/data-$ts_part.tgz.enc" ]; then
        data_archive="$dump_dir/data-$ts_part.tgz.enc"
      elif [ -f "$dump_dir/data-$ts_part.tgz" ]; then
        data_archive="$dump_dir/data-$ts_part.tgz"
      fi
      ;;
  esac
  if [ -z "$data_archive" ] && [ -z "${2:-}" ]; then
    data_archive=$(ls -t "$dump_dir"/data-*.tgz.enc 2>/dev/null | head -1 || true)
  fi
  if [ -n "$data_archive" ]; then
    verify_data_archive "$data_archive" "$tmp/data.tgz"
    echo "verify OK: $dump ($(wc -c < "$tmp/dump") bytes, pg_restore --list succeeded); $data_archive verified"
  elif [ -z "${KUDETA_SECRET_KEY:-}" ]; then
    echo "verify: matching data-*.tgz.enc not found for $dump (required to verify data/secret.key when KUDETA_SECRET_KEY is unset)" >&2
    exit 1
  else
    echo "verify OK: $dump ($(wc -c < "$tmp/dump") bytes, pg_restore --list succeeded)"
  fi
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

need_secret_key=0
if [ -z "${KUDETA_SECRET_KEY:-}" ] && secret_key_exists; then
  need_secret_key=1
fi

tar_data() {
  local out=$1
  local use_sudo=0
  local compress_cmd=gzip
  if sudo -n true 2>/dev/null; then
    use_sudo=1
  fi
  if command -v pigz >/dev/null 2>&1; then
    compress_cmd=pigz
  fi
  if [ "$need_secret_key" -eq 1 ]; then
    if [ "$use_sudo" -eq 1 ]; then
      sudo -n test -r data/secret.key || { echo "backup: data/secret.key is not readable even with sudo" >&2; exit 1; }
    elif [ ! -r data/secret.key ]; then
      echo "backup: KUDETA_SECRET_KEY is unset and data/secret.key is unreadable; grant passwordless sudo or run as the key owner" >&2
      exit 1
    fi
  fi
  # Exclude disposable high-churn directories and live SQLite WAL files while
  # preserving data/secret.key, data/.opsec, data/sessions, data/tasks artifacts,
  # data/traffic/_ca, and data/transcripts.
  local tar_excludes=(
    --exclude='./backups'
    --exclude='data/traffic/_blobs'
    --exclude='data/traffic/_index'
    --exclude='data/traffic/_delete_staging'
    --exclude='data/tasks/*/cmd-output'
    --exclude='tasks/*/browser-*'
    --exclude='data/tasks/*/browser-*'
    --exclude='data/.delete-staging'
  )
  # data/.opsec is root-owned 0700 (written by the container), so a plain user tar
  # skips it. Use sudo when it is available without a password; stream through gzip
  # so the archive itself stays user-owned.
  if [ "$use_sudo" -eq 1 ]; then
    sudo -n tar -c --ignore-failed-read "${tar_excludes[@]}" data | "$compress_cmd" -c > "$out"
  else
    tar -c --ignore-failed-read "${tar_excludes[@]}" data | "$compress_cmd" -c > "$out"
  fi
}

tar_data "$stage/data-$ts.tgz"

enc "$stage/db-$ts.dump"
enc "$stage/data-$ts.tgz"

# Belt and braces: the encrypted dump and data archive must decrypt cleanly before older copies go.
dec "$stage/db-$ts.dump.enc" "$stage/verify.dump"
list_dump "$stage/verify.dump"
rm -f "$stage/verify.dump"

dec "$stage/data-$ts.tgz.enc" "$stage/verify.tgz"
# Capture the tar listing once to validate archive integrity and secret.key in a single pass.
tar -tzf "$stage/verify.tgz" > "$stage/verify.list"
if [ -z "${KUDETA_SECRET_KEY:-}" ] && { [ "$need_secret_key" -eq 1 ] || secret_key_exists; } && ! listing_has_secret_key "$stage/verify.list"; then
  echo "backup: decrypted data archive is missing data/secret.key" >&2
  exit 1
fi
rm -f "$stage/verify.tgz" "$stage/verify.list"

mv "$stage/db-$ts.dump.enc" "$BACKUP_DIR/db-$ts.dump.enc"
mv "$stage/data-$ts.tgz.enc" "$BACKUP_DIR/data-$ts.tgz.enc"


# Keep 14 days of encrypted archives; also mop up plaintext left by older versions.
find "$BACKUP_DIR" -type f \
  \( -name '*.dump.enc' -o -name '*.tgz.enc' -o -name '*.dump' -o -name '*.tgz' \) \
  -mtime +14 -delete
echo "backup $ts: $(du -sh "$BACKUP_DIR"/*-"$ts".* | tr '\n' ' ')"
