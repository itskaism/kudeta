#!/usr/bin/env bash
# sliver.sh — non-interactive sliver-client wrapper.
#
#   export SLIVER_CONFIG=~/.sliver-client/configs/<server>.cfg   # file or single-file dir
#   sliver.sh connect
#   sliver.sh sessions
#   sliver.sh use <session>
#   sliver.sh exec  [session] -- <cmd> [args...]
#   sliver.sh upload <session> <local> [remote]
#   sliver.sh kill  <session>
#
# Sessions are addressed by the local name `<host>-<yyyymmdd>`; a sliver session
# ID (or ID prefix, or the server-side name) also works. `exec`/`upload` may omit
# the session to use the one selected with `use`.
#
# C2_HOME (default ~/.cache/kudeta/c2) holds the name registry and current target.
# C2_TTL_DAYS (default 7) is the kill-date promised for every new session.
set -euo pipefail

C2_HOME="${C2_HOME:-${XDG_CACHE_HOME:-$HOME/.cache}/kudeta/c2}"
TTL_DAYS="${C2_TTL_DAYS:-7}"
here=$(cd "$(dirname "$0")" && pwd)

usage() { awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"; }

die() { echo "sliver: $*" >&2; exit 1; }

case "${1:-help}" in
  -h|--help|help) usage; exit 0 ;;
  connect|sessions|use|exec|upload|kill) ;;
  *) die "unknown command '$1' (try: help)" ;;
esac

# --- prerequisites ----------------------------------------------------------
SLIVER_BIN="${SLIVER_CLIENT:-}"
if [ -z "$SLIVER_BIN" ]; then
  if [ -x "$here/bin/sliver-client" ]; then SLIVER_BIN="$here/bin/sliver-client"
  elif command -v sliver-client >/dev/null 2>&1; then SLIVER_BIN=$(command -v sliver-client)
  else die "sliver-client not found; run: bash $here/install.sh"; fi
fi
[ -x "$SLIVER_BIN" ] || die "$SLIVER_BIN is not executable"

[ -n "${SLIVER_CONFIG:-}" ] || die "set SLIVER_CONFIG to a sliver-client .cfg (or a directory holding exactly one)"
if [ -d "$SLIVER_CONFIG" ]; then
  n=$(find "$SLIVER_CONFIG" -maxdepth 1 -type f -name '*.cfg' | wc -l)
  [ "$n" = 1 ] || die "$SLIVER_CONFIG holds $n .cfg files; point SLIVER_CONFIG at one"
  SLIVER_CONFIG=$(find "$SLIVER_CONFIG" -maxdepth 1 -type f -name '*.cfg' | head -1)
fi
[ -r "$SLIVER_CONFIG" ] || die "cannot read SLIVER_CONFIG ($SLIVER_CONFIG)"

# sliver-client only looks in $SLIVER_CLIENT_ROOT_DIR/configs, so stage the one
# config the operator named and nothing else (a second file triggers a prompt).
export SLIVER_CLIENT_ROOT_DIR="$C2_HOME/sliver"
mkdir -p "$SLIVER_CLIENT_ROOT_DIR/configs" "$C2_HOME/names"
chmod 700 "$C2_HOME" "$SLIVER_CLIENT_ROOT_DIR" 2>/dev/null || true
ln -sfn "$(cd "$(dirname "$SLIVER_CONFIG")" && pwd)/$(basename "$SLIVER_CONFIG")" \
  "$SLIVER_CLIENT_ROOT_DIR/configs/active.cfg"

# --- helpers ----------------------------------------------------------------
# Console output carries ANSI, carriage returns and a session table padded with
# runs of spaces. Normalise to tab-separated fields.
normalise() {
  sed -E $'s/\x1b\\[[0-9;]*[A-Za-z]//g; s/\\r/\\n/g; s/^[[:space:]]+//; s/^.*[^A-Za-z]ID {2,}Name {2,}/ID\tName\t/; s/ {2,}/\t/g; s/[[:space:]]+$//'
}

# Run one console script; stdout is normalised, stderr passes through.
sliver_run() {
  local script=$1 timeout_s=${SLIVER_TIMEOUT:-180} raw rc
  set +e
  raw=$(printf '%s\n' "$script" | timeout "$timeout_s" "$SLIVER_BIN" 2>&1)
  rc=$?
  set -e
  [ "$rc" = 124 ] && die "timed out after ${timeout_s}s: $script"
  printf '%s\n' "$raw" | normalise
}

failed() {
  grep -qE '\[-\]|Connection to server failed|No config files found|Invalid session|does not exist' <<<"$1"
}

# Session table -> `id<TAB>name<TAB>transport<TAB>remote<TAB>host<TAB>user<TAB>process<TAB>os<TAB>last`.
list_sessions() {
  local raw
  raw=$(sliver_run 'sessions') || return 1
  failed "$raw" && { printf '%s\n' "$raw" >&2; return 1; }
  # Map by header name: column order and presence change with OS and terminal width.
  awk -F'\t' '
    /^[[:space:]]*ID[[:space:]]/ {
      for (i = 1; i <= NF; i++) { c = $i; gsub(/^[[:space:]]+/, "", c); col[c] = i }
      next
    }
    col["ID"] && $col["ID"] ~ /^[0-9a-fA-F]+$/ {
      printf "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", $col["ID"], get("Name"),
        get("Transport"), get("Remote Address"), get("Hostname"), get("Username"),
        get("Process (PID)"), get("Operating System"), get("Last Message")
    }
    function get(k) { return (k in col) ? $(col[k]) : "" }
  ' <<<"$raw"
}

# Name registry: one file per session ID holding the local name.
name_of() {  # id -> local name, allocating one on first sight
  local id=$1 host=$2 name f
  f="$C2_HOME/names/$id"
  if [ -s "$f" ]; then cut -f1 "$f"; return; fi
  name="$(printf '%s' "${host:-unknown}" | tr '[:upper:]' '[:lower:]' | sed -E 's/[^a-z0-9._]+/-/g; s/^-+|-+$//g; s/^$/unknown/')-$(date +%Y%m%d)"
  local base=$name i=2
  while grep -qx -- "$name" "$C2_HOME"/names/* 2>/dev/null; do name="$base-$i"; i=$((i+1)); done
  printf '%s\n' "$name" > "$f"
  printf '%s\n' "$name"
}

kill_date() {  # id -> date the session should be killed by
  local f="$C2_HOME/names/$1" born
  born=$(stat -c %Y "$f" 2>/dev/null || date +%s)
  date -d "@$((born + TTL_DAYS * 86400))" +%Y-%m-%d
}

# Resolve a name, ID prefix or server-side name to `<id><TAB><name>`.
resolve() {
  local want=$1 f id name
  [ -n "$want" ] || die "session required (see: sliver.sh sessions)"
  if [ -f "$C2_HOME/names/$want" ]; then
    printf '%s\t%s\n' "$want" "$(cut -f1 "$C2_HOME/names/$want")"; return
  fi
  for f in "$C2_HOME"/names/*; do
    [ -e "$f" ] || continue
    if [ "$(cat "$f")" = "$want" ]; then
      printf '%s\t%s\n' "$(basename "$f")" "$want"; return
    fi
  done
  local table
  table=$(list_sessions) || exit 1
  id=$(awk -F'\t' -v w="$want" 'index($1, w) == 1 || $2 == w { print $1; exit }' <<<"$table")
  [ -n "$id" ] || die "no session matches '$want'"
  printf '%s\t%s\n' "$id" "$(name_of "$id" "$(awk -F'\t' -v i="$id" '$1 == i { print $5 }' <<<"$table")")"
}

# Resolve into picked_id / picked_name, aborting with the resolver's message.
pick() {
  local res
  res=$(resolve "${1:-}") || exit 1
  IFS=$'\t' read -r picked_id picked_name <<<"$res"
  [ -n "$picked_id" ] || exit 1
}

# Current target set by `use`, if any.
current() {
  local f="$C2_HOME/current"
  [ -s "$f" ] || die "no current session; pass one or run: sliver.sh use <session>"
  cut -f1,2 "$f"
}

# --- commands ---------------------------------------------------------------
cmd_connect() {
  local raw target
  raw=$(sliver_run 'sessions') || exit 1
  failed "$raw" && { printf '%s\n' "$raw" >&2; exit 1; }
  target=$(jq -r '"\(.lhost // .host // "?")"' "$SLIVER_CONFIG" 2>/dev/null || echo '?')
  echo "connected: $target  config=$SLIVER_CONFIG"
  local n
  n=$(awk -F'\t' 'NF && $1 ~ /^[0-9a-fA-F]+$/ { c++ } END { print c + 0 }' <<<"$raw")
  echo "sessions: $n"
}

cmd_sessions() {
  local table id name host user os arch transport remote last proc kd
  table=$(list_sessions) || exit 1
  if [ -z "$table" ]; then echo "no sessions"; return 0; fi
  printf 'NAME\tID\tUSER@HOST\tOS/ARCH\tTRANSPORT\tLAST\tKILL-BY\n'
  while IFS=$'\t' read -r id name transport remote host user proc os last _; do
    [ -n "$id" ] || continue
    name=$(name_of "$id" "$host")
    arch=${os#*/}; os=${os%%/*}
    printf '%s\t%s\t%s@%s\t%s\t%s\t%s\t%s\n' \
      "$name" "$id" "${user:-?}" "${host:-?}" "${os:-?}/${arch:-?}" "${transport:-?}" "${last:-?}" "$(kill_date "$id")"
  done <<<"$table" | column -t -s $'\t'
  # Kill-date reminder for anything already overdue.
  while IFS=$'\t' read -r id name transport remote host user proc os last _; do
    [ -n "$id" ] || continue
    kd=$(kill_date "$id")
    if [[ "$kd" < "$(date +%Y-%m-%d)" ]]; then
      echo "overdue: $(cat "$C2_HOME/names/$id" 2>/dev/null) ($id) was due $kd" >&2
    fi
  done <<<"$table"
  return 0
}

cmd_use() {
  local id name
  pick "${1:-}"; id=$picked_id name=$picked_name
  printf '%s\t%s\n' "$id" "$name" > "$C2_HOME/current"
  echo "current: $name ($id)"
  echo "kill by $(kill_date "$id")  ->  sliver.sh kill $name"
}

cmd_exec() {
  local target="" t
  t=$(current 2>/dev/null || true)
  if [ $# -gt 0 ] && [ "$1" != "--" ]; then target=$1; else target=${t%%$'\t'*}; fi
  [ $# -gt 0 ] && [ "$1" != "--" ] && shift
  [ "${1:-}" = "--" ] && shift
  [ $# -gt 0 ] || die "usage: sliver.sh exec [session] -- <cmd> [args...]"
  local id name
  pick "$target"; id=$picked_id name=$picked_name
  local out
  out=$(sliver_run "use $id
exec -- $(printf '%q ' "$@")")
  printf '%s\n' "$out" | grep -vE '^Active session |^Execute: ' || true
  failed "$out" && exit 1
  return 0
}

cmd_upload() {
  local target=${1:-} local=${2:-} remote=${3:-} id name out
  [ -n "${local:-}" ] || die "usage: sliver.sh upload <session> <local> [remote]"
  [ -r "$local" ] || die "cannot read $local"
  pick "$target"; id=$picked_id name=$picked_name
  out=$(sliver_run "use $id
upload $local${remote:+ $remote}")
  printf '%s\n' "$out" | grep -vE '^Active session ' || true
  failed "$out" && exit 1
  return 0
}

cmd_kill() {
  local id name
  pick "${1:-}"; id=$picked_id name=$picked_name
  local out
  out=$(sliver_run "sessions --kill $id")
  printf '%s\n' "$out" | grep -vE '^\[.\] (WARNING|Killed .* is not running)' || true
  failed "$out" && exit 1
  rm -f "$C2_HOME/names/$id"
  grep -q "	$name$" "$C2_HOME/current" 2>/dev/null && rm -f "$C2_HOME/current"
  echo "killed: $name ($id)"
}

case "$1" in
  connect) cmd_connect ;;
  sessions) cmd_sessions ;;
  use) shift; cmd_use "$@" ;;
  exec) shift; cmd_exec "$@" ;;
  upload) shift; cmd_upload "$@" ;;
  kill) shift; cmd_kill "$@" ;;
esac
