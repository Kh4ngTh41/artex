#!/usr/bin/env bash
# Runs the locally built ARTEX (scripts/build-local.sh) against the PostgreSQL
# container published by docker-compose.db.yml. No sandbox runner here, so
# agent commands run on this machine (ARTEX_SANDBOX=off).
set -euo pipefail
cd "$(dirname "$0")/.."
[ -x local/artex ] || { echo "local/artex not found: run scripts/build-local.sh first" >&2; exit 1; }
envval() { grep -E "^$1=" .env 2>/dev/null | tail -1 | cut -d= -f2- | tr -d '\r'; }
export ARTEX_PG_HOST=127.0.0.1
export ARTEX_PG_PORT="${ARTEX_LOCAL_PG_PORT:-55432}"
export ARTEX_PG_USER="$(envval POSTGRES_USER)"; ARTEX_PG_USER="${ARTEX_PG_USER:-artex}"
export ARTEX_PG_PASSWORD="$(envval POSTGRES_PASSWORD)"
export ARTEX_PG_DBNAME="$(envval POSTGRES_DB)"; ARTEX_PG_DBNAME="${ARTEX_PG_DBNAME:-artex}"
export ARTEX_PG_SSLMODE=disable
export ARTEX_SANDBOX=off
# Development-only: a non-root host run cannot drop agent processes to another
# uid, so the fail-closed isolation self-test is opted out explicitly. Agent
# commands run as your user and can read your files.
export ARTEX_ALLOW_UNISOLATED=1
# claude-code profiles without a key use the claude CLI login of this user
# (~/.claude, from `claude` / `claude login`). Set ARTEX_CCP_USE_CLI_LOGIN=0 to
# use CLAUDE_CODE_OAUTH_TOKEN from .env instead.
export ARTEX_CCP_USE_CLI_LOGIN="${ARTEX_CCP_USE_CLI_LOGIN:-1}"
tok="$(envval CLAUDE_CODE_OAUTH_TOKEN)"; [ -n "$tok" ] && export CLAUDE_CODE_OAUTH_TOKEN="$tok"
unset ARTEX_RUNNER_URL ARTEX_RUNNER_TOKEN
cd local
exec ./artex -addr 127.0.0.1:8787 -proxy 127.0.0.1:8788 -exec-uid=-1 -exec-gid=-1 "$@"
