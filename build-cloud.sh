#!/usr/bin/env bash
set -euo pipefail

# 1. Install frontend (Next.js) dependencies and build the static export.
echo "[*] Building Frontend..."
cd web
npm ci
npm run build:static
cd ..

# 2. Replace the embed directory with the fresh export; a plain copy would keep
#    assets deleted from the new build.
echo "[*] Copying static assets..."
rm -rf server/webui/dist
cp -r web/out server/webui/dist

# 3. Compile the single Go binary (the embedui tag is required).
echo "[*] Compiling Go Backend..."
CGO_ENABLED=0 go build -tags embedui -o kudeta ./cmd/kudeta

echo "[+] Build Completed successfully!"
