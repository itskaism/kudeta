#!/usr/bin/env bash
# Dev mode: run the backend (:8787) + traffic proxy (:8788) together with the frontend next dev (:5173).
# The frontend reverse-proxies /api to the backend; Ctrl-C exits everything.
#
# For the single-binary mode (frontend embedded), see the "Single binary" section of the README; it does not use this script.
set -euo pipefail
cd "$(dirname "$0")"

# On exit, kill all child processes in this process group (backend + frontend).
cleanup() { kill 0 2>/dev/null || true; }
trap cleanup EXIT INT TERM

# Ensure Linux isolated-executor helper binaries are built and discoverable without sudo.
if [ "$(uname -s)" = "Linux" ]; then
  mkdir -p .bin
  CGO_ENABLED=0 go build -o .bin/kudeta-egress-relay ./cmd/kudeta-egress-relay
  CGO_ENABLED=0 go build -o .bin/kudeta-files ./cmd/kudeta-files
  export PATH="$(pwd)/.bin:$PATH"
  export KUDETA_FILES_HELPER="${KUDETA_FILES_HELPER:-$(pwd)/.bin/kudeta-files}"
fi

# Backend (plain go run, frontend not embedded); the concurrent work agent count is configured under "System Settings".
go run ./cmd/kudeta -addr :8787 -proxy 127.0.0.1:8788 &

# Frontend hot reload (Vite/Next dev server, /api reverse-proxied to :8787).
( cd web && npm run dev ) &

echo "[dev] backend :8787 / proxy :8788 / frontend http://localhost:5173  (Ctrl-C to exit)"
wait
