#!/usr/bin/env bash
# Stops the background ARTEX started by hunt-intigriti.sh. Leaves Postgres up
# (stop it with: docker compose -f docker-compose.yml -f docker-compose.db.yml stop postgres).
set -euo pipefail
cd "$(dirname "$0")/.."
if [ -f local/artex.pid ]; then
  pid="$(cat local/artex.pid)"
  if kill -0 "$pid" 2>/dev/null; then
    # run-local.sh exec's artex, so the pid is artex itself; kill the group too.
    kill "$pid" 2>/dev/null || true
    pkill -P "$pid" 2>/dev/null || true
    echo "stopped ARTEX (pid $pid)"
  else
    echo "no running ARTEX for pid $pid"
  fi
  rm -f local/artex.pid
else
  # run-local.sh does `cd local && exec ./artex -addr ...`, so the cmdline is "./artex -addr ...".
  pkill -f './artex -addr 127.0.0.1:8787' 2>/dev/null && echo "stopped ARTEX by match" || echo "no local/artex.pid and nothing matched"
fi
