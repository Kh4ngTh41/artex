#!/usr/bin/env bash
# Runs the locally built ARTEX (scripts/build-local.sh) against the PostgreSQL
# container published by docker-compose.db.yml. No sandbox runner here, so
# agent commands run on this machine (ARTEX_SANDBOX=off).
set -euo pipefail
cd "$(dirname "$0")/.."
[ -x local/artex ] || { echo "local/artex not found: run scripts/build-local.sh first" >&2; exit 1; }
# Returns the value of a key in .env, or empty. The `|| true` keeps a missing
# key from failing the pipeline under `set -o pipefail` (which would abort the
# whole script when reading an optional var like ARTEX_TARGET_USER_AGENT).
envval() { { grep -E "^$1=" .env 2>/dev/null | tail -1 | cut -d= -f2- | tr -d '\r'; } || true; }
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
# Target traffic controls, from .env (unless already exported):
#   ARTEX_TARGET_HEADERS  JSON object of header->value set on every request to a
#                         target (e.g. a bug-bounty required identification header).
#   ARTEX_NOISE_PROFILE   off|quiet(2 rps)|balanced(5 rps)|aggressive(20 rps) rate cap.
#   ARTEX_TARGET_USER_AGENT  User-Agent for requests that set none.
th="$(envval ARTEX_TARGET_HEADERS)"; [ -n "$th" ] && export ARTEX_TARGET_HEADERS="${ARTEX_TARGET_HEADERS:-$th}"
np="$(envval ARTEX_NOISE_PROFILE)";  [ -n "$np" ] && export ARTEX_NOISE_PROFILE="${ARTEX_NOISE_PROFILE:-$np}"
ua="$(envval ARTEX_TARGET_USER_AGENT)"; [ -n "$ua" ] && export ARTEX_TARGET_USER_AGENT="${ARTEX_TARGET_USER_AGENT:-$ua}"
unset ARTEX_RUNNER_URL ARTEX_RUNNER_TOKEN
cd local
exec ./artex -addr 127.0.0.1:8787 -proxy 127.0.0.1:8788 -exec-uid=-1 -exec-gid=-1 "$@"
