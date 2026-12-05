#!/usr/bin/env bash
# Builds the ARTEX single binary with the embedded UI into ./local/artex.
# The binary keeps its keys and data under ./local (the repo's data/ and keys/
# belong to the Docker container and are root-owned).
set -euo pipefail
cd "$(dirname "$0")/.."
export NODE_OPTIONS="${NODE_OPTIONS:---max-old-space-size=2048}"
( cd web && { [ -d node_modules ] || npm ci --ignore-scripts; } && npm run build:static )
rm -rf server/webui/dist && mkdir -p server/webui && cp -r web/out server/webui/dist
mkdir -p local
rev="$(git rev-parse HEAD 2>/dev/null || true)"
ver="$(git describe --tags --always 2>/dev/null || echo dev)"
GOMAXPROCS="${GOMAXPROCS:-2}" CGO_ENABLED=0 go build -tags embedui -trimpath \
  -ldflags "-X main.version=${ver} -X main.revision=${rev}" -o local/artex ./cmd/artex
[ -e local/skills ] || ln -s ../skills local/skills
echo "built local/artex (${ver})"
