#!/usr/bin/env bash
set -euo pipefail

# Render assigns PORT at random, so pass it through as the listen address.
# Keep the default skill and data paths.
: "${PORT:?PORT must be set}"
echo "[*] Starting KUDETA Server on port :$PORT"
exec ./kudeta -addr ":$PORT"
