#!/usr/bin/env bash
# Creates two LLM profiles (main + advisor) through the ARTEX API, either
# Anthropic API profiles or claude-code profiles (Claude subscription through
# the claude CLI, docs/claude-code-provider.md),
# activates the main one, and binds planner/worker/mainagent to them.
# Secrets are read with `read -s` and sent only to the local ARTEX server.
set -euo pipefail

URL="${ARTEX_URL:-http://127.0.0.1:8787}"
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }

ask() { local p="$1" d="${2:-}" a; read -rp "$p${d:+ [$d]}: " a; echo "${a:-$d}"; }
json_get() { python3 -c 'import json,sys; print(json.load(sys.stdin).get(sys.argv[1], ""))' "$1"; }

read -rsp "ARTEX admin password (user ARTEX): " PASS; echo
FORMAT="$(ask 'Format: claude-code (subscription) or anthropic (API key)' 'claude-code')"
case "$FORMAT" in
  claude-code)
    read -rsp "Claude Code token from 'claude setup-token' (empty = CLAUDE_CODE_OAUTH_TOKEN of the server): " KEY; echo
    KEY="$(printf %s "$KEY" | tr -d '[:space:]')"
    # A terminal-wrapped token pasted here arrives cut at the line break, and its
    # second half lands in the next prompt. Refuse a short token outright.
    if [ -n "$KEY" ] && [ "${#KEY}" -lt 100 ]; then
      echo "token is only ${#KEY} characters (a full one is over 100): it was probably cut at a line break." >&2
      echo "Join it into one line first, or leave this empty to use CLAUDE_CODE_OAUTH_TOKEN from .env." >&2
      exit 1
    fi
    BASE="" ;;
  anthropic)
    read -rsp "Anthropic API key (sk-ant-...): " KEY; echo
    [ -n "$KEY" ] || { echo "an API key is required for the anthropic format" >&2; exit 1; }
    BASE="$(ask 'Base URL' 'https://api.anthropic.com')" ;;
  *) echo "unknown format: $FORMAT" >&2; exit 1 ;;
esac
MAIN_MODEL="$(ask 'Main model' 'claude-sonnet-5-5')"
ADV_MODEL="$(ask 'Advisor model (empty = no advisor)' 'claude-opus-5-5')"

LOGIN="$(python3 -c 'import json,sys; print(json.dumps({"username":"ARTEX","password":sys.argv[1]}))' "$PASS")"
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' -d "$LOGIN" | json_get token)" \
  || { echo "login failed: check the password" >&2; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token returned" >&2; exit 1; }
api() { curl -fsS -X "$1" "$URL$2" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$3"; }

profile_body() { # name model
  python3 -c 'import json,sys; print(json.dumps({"name":sys.argv[1],"format":sys.argv[5],"base_url":sys.argv[2],"model":sys.argv[3],"api_key":sys.argv[4],"streaming":True}))' \
    "$1" "$BASE" "$2" "$KEY" "$FORMAT"
}

MAIN_ID="$(api POST /api/llm/profiles "$(profile_body "Main · $MAIN_MODEL" "$MAIN_MODEL")" | json_get id)"
echo "[+] main profile id=$MAIN_ID ($MAIN_MODEL)"
ADV_ID=null
if [ -n "$ADV_MODEL" ]; then
  ADV_ID="$(api POST /api/llm/profiles "$(profile_body "Advisor · $ADV_MODEL" "$ADV_MODEL")" | json_get id)"
  echo "[+] advisor profile id=$ADV_ID ($ADV_MODEL)"
fi

api POST /api/llm/profiles/active "{\"id\": $MAIN_ID}" >/dev/null && echo "[+] main profile set as active"

for agent in planner worker mainagent; do
  if api PUT "/api/agents/$agent/config" "{\"llm_profile_id\": $MAIN_ID, \"advisor_llm_profile_id\": $ADV_ID}" >/dev/null; then
    echo "[+] $agent: main=$MAIN_ID advisor=$ADV_ID"
  else
    echo "[!] $agent: could not save config" >&2
  fi
done
echo "Done. Check System → LLM and System → Agents in the UI."
