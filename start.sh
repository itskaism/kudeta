#!/bin/sh
# KUDETA supervisor start script (Linux / macOS / Docker ENTRYPOINT)
#
# Usage:
#   ./start.sh                       run in the foreground (Ctrl-C to stop)
#   nohup ./start.sh >kudeta.log 2>&1 &   run persistently in the background
#   ./start.sh -addr :9000           extra arguments are passed through to kudeta as-is
#
# It does exactly one thing: run kudeta and, once the process exits, decide by exit code whether to relaunch it.
#
#   0      user stopped normally  -> exit the loop
#   other  crash               -> rerun after backoff (1→2→4... up to 60 seconds)
set -u

cd "$(dirname "$0")" || exit 1

# Expose locally built companion helpers (.bin/) without requiring a system-wide /usr/local/bin install.
if [ -d "$(pwd)/.bin" ]; then
	PATH="$(pwd)/.bin:$PATH"
	export PATH
	if [ -z "${KUDETA_FILES_HELPER:-}" ] && [ -x "$(pwd)/.bin/kudeta-files" ]; then
		KUDETA_FILES_HELPER="$(pwd)/.bin/kudeta-files"
		export KUDETA_FILES_HELPER
	fi
fi

BIN=./kudeta
[ -x "$BIN" ] || { echo "[kudeta] executable $BIN not found" >&2; exit 1; }

# Run one-shot kudeta subcommands directly so CI exit codes (0, 1, 2) propagate
# immediately without entering the supervisor restart loop.
# `docker run kudeta:fix arsenal doctor` also runs the CLI instead of starting
# the server with "arsenal doctor" as flags. Bare flags and no args start kudeta.
if [ "$#" -gt 0 ]; then
	case "$1" in
		scan|help|--help|-h|version)
			exec "$BIN" "$@"
			;;
		-*) ;;
		*)
			if command -v "$1" >/dev/null 2>&1; then
				cmd=$1
				shift
				exec "$cmd" "$@"
			fi
			;;
	esac
fi

MAX_DELAY=60

child=0
stopping=0

# Forward stop signals to kudeta itself.
#
# Under Docker this is required: docker stop sends SIGTERM only to PID 1 (this script),
# never to the child. Without forwarding, kudeta never sees the signal and cannot shut down gracefully; after 10 seconds it gets
# hard-killed by SIGKILL and any running task is cut off mid-flight.
forward() {
	stopping=1
	if [ "$child" -ne 0 ]; then
		kill -TERM "$child" 2>/dev/null || true
	fi
}
trap forward INT TERM

delay=1
while :; do
	"$BIN" "$@" &
	child=$!

	# A signal interrupts wait and makes it return >128. At that point the child is still shutting down gracefully;
	# wait must be called once more to get its real exit code.
	wait "$child"
	code=$?
	if [ "$code" -gt 128 ]; then
		wait "$child"
		code=$?
	fi
	child=0

	if [ "$stopping" -eq 1 ]; then
		echo "[kudeta] stopped"
		exit 0
	fi

	case "$code" in
		0)
			echo "[kudeta] exited normally"
			exit 0
			;;
		*)
			echo "[kudeta] abnormal exit (code=$code), restarting in ${delay}s" >&2
			sleep "$delay"
			delay=$((delay * 2))
			[ "$delay" -gt "$MAX_DELAY" ] && delay=$MAX_DELAY
			;;
	esac
done
