#!/usr/bin/env bash
# Creates the first, smallest Microsoft Edge bounty task in ARTEX: a local-only
# lab + inventory of Edge-only internal pages (edge:// vs chrome://), with a
# check that web content cannot reach them. No Microsoft service is touched;
# the only network use is downloading the Edge .deb.
set -euo pipefail

URL="${ARTEX_URL:-http://127.0.0.1:8787}"
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }

read -rsp "ARTEX admin password (user ARTEX): " PASS; echo
LOGIN="$(python3 -c 'import json,sys; print(json.dumps({"username":"ARTEX","password":sys.argv[1]}))' "$PASS")"
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' -d "$LOGIN" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))')" \
  || { echo "login failed: check the password" >&2; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token returned" >&2; exit 1; }

BODY="$(python3 - <<'EOF'
import json
goal = """Local lab only, target http://127.0.0.1:18080/ and the Edge binary under ./edge-lab/ in the task workspace.

1. Lab: download the latest Microsoft Edge Stable .deb for Linux from https://packages.microsoft.com/repos/edge/pool/main/m/microsoft-edge-stable/ and unpack it WITHOUT root (dpkg-deb -x) into ./edge-lab/. Record the exact Edge version. Use the installed /usr/bin/google-chrome as the Chrome baseline and record its version.
2. Inventory: in headless mode with a throwaway profile (--user-data-dir in the workspace), list Edge's internal pages (edge://edge-urls and edge://about) and Chrome's (chrome://chrome-urls). Produce the list of internal pages that exist in Edge but not in Chrome.
3. Reachability: serve a small local test page on 127.0.0.1:18080 that tries to open, frame, fetch and redirect to each Edge-only internal page (window.open, iframe, location, link click, fetch). Run it in Edge and in Chrome (for the Chrome equivalents) with Playwright or CDP and record which attempts are blocked.

Success: a table of Edge-only internal pages with, for each, whether web content can reach it in Edge, and the same check in Chrome. Report a finding ONLY if web content reaches an Edge-only internal page (or data from it) while the Chrome equivalent is blocked, with a minimal PoC page and exact steps. No Microsoft online service, account or sync may be used; no edge://flags changes; default security settings only."""
desc = "Edge bounty, step 1 (easiest): local Edge lab + inventory of Edge-only internal pages and whether web content can reach them, Edge vs Chrome."
print(json.dumps({
  "name": "Edge bounty #1: Edge-only internal pages (local)",
  "description": desc,
  "goal": goal,
  "timeout_seconds": 5400,
  "seed_first_intent": True,
  "coverage_enabled": False,
}))
EOF
)"

RESP="$(curl -sS -X POST "$URL/api/tasks" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$BODY")"
ID="$(printf %s "$RESP" | python3 -c 'import json,sys
try: d=json.load(sys.stdin); print(d.get("id") or d.get("task_id") or (d.get("task") or {}).get("id") or "")
except Exception: print("")')"
if [ -n "$ID" ]; then
  echo "[+] task created: $ID"
  echo "    $URL/function/tasks/detail?id=$ID"
else
  echo "task creation failed: $RESP" >&2
  exit 1
fi
