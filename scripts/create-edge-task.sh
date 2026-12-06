#!/usr/bin/env bash
# Creates a local-only Microsoft Edge bounty task in ARTEX.
#   scripts/create-edge-task.sh 1   inventory of Edge-only internal pages (edge:// vs chrome://)
#   scripts/create-edge-task.sh 2   hunt: Immersive Reader (read://) sanitization and origin spoofing
# Edge is expected at /usr/bin/microsoft-edge-stable (apt install), Chrome at
# /usr/bin/google-chrome. No Microsoft online service is touched.
set -euo pipefail

TASK="${1:-2}"
# Task 2 inherits task 1 (id 3) read-only unless SOURCE_TASKS is set; SOURCE_TASKS= disables it.
if [ "$TASK" = 2 ] && [ -z "${SOURCE_TASKS+x}" ]; then export SOURCE_TASKS=3; fi
URL="${ARTEX_URL:-http://127.0.0.1:8787}"
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }
command -v microsoft-edge-stable >/dev/null || { echo "microsoft-edge-stable not found: install Edge first" >&2; exit 1; }

read -rsp "ARTEX admin password (user ARTEX): " PASS; echo
LOGIN="$(python3 -c 'import json,sys; print(json.dumps({"username":"ARTEX","password":sys.argv[1]}))' "$PASS")"
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' -d "$LOGIN" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))')" \
  || { echo "login failed: check the password" >&2; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token returned" >&2; exit 1; }

BODY="$(python3 - "$TASK" <<'EOF'
import json, os, sys

common = """
Lab rules: Edge is /usr/bin/microsoft-edge-stable, the Chrome baseline is /usr/bin/google-chrome; record both exact versions first. Use a throwaway profile (--user-data-dir inside the task workspace) per run. Drive the browsers with Playwright (executable_path) or CDP; if a feature needs a headed browser, run it under xvfb-run. Serve test pages only on the 127.0.0.1 port named in the goal (python3 -m http.server or a tiny script). Default security settings only: no edge://flags, no disabled sandbox, no extra command-line switches that weaken security. No Microsoft online service, account, sync or Copilot may be used.
Working style (lessons from task 1): split work into small batches with short timeouts and write raw results to JSON files in the work dir as you go, so a budget cut loses nothing. Record facts with source tool_output whose summary is one or a few output lines copied character-for-character (no paraphrase): paraphrased facts are rejected and cost whole rounds. Do not re-run what an earlier intent already saved; read its files first.
Report a finding ONLY with: a minimal PoC page, exact numbered steps a human can repeat in a normal (headed) Edge Stable, the Edge and Chrome versions, and proof that it does not reproduce in Chrome. Everything else goes into a final notes summary, not a finding."""

tasks = {
"1": dict(
  name="Edge bounty #1: Edge-only internal pages (local)",
  desc="Edge bounty, step 1: inventory of Edge-only internal pages and whether web content can reach them, Edge vs Chrome.",
  goal="""Local lab only, target http://127.0.0.1:18081/ and the installed Edge.
1. List Edge's internal pages (edge://edge-urls, edge://about) and Chrome's (chrome://chrome-urls); produce the list of internal pages that exist in Edge but not in Chrome.
2. Serve a test page on 127.0.0.1:18081 that tries to open, frame, fetch and redirect to each Edge-only internal page (window.open, iframe, location, link click, fetch) and run it in Edge and in Chrome for the Chrome equivalents; record which attempts are blocked.
Success: a table of Edge-only internal pages with reachability from web content in Edge vs Chrome. A finding only if web content reaches an Edge-only internal page or its data while Chrome blocks the equivalent."""),
"2": dict(
  name="Edge bounty #2: Immersive Reader read:// (local)",
  desc="Edge bounty hunt: Immersive Reader (read:// scheme, Edge-only) content sanitization, script execution and origin/URL spoofing.",
  goal="""Local lab only, target http://127.0.0.1:18080/ rendered through Edge's Immersive Reader (read:// scheme, e.g. read://http_127.0.0.1_18080/?url=http://127.0.0.1:18080/article.html). Immersive Reader does not exist in Chrome, so any security bug in it is Edge-only.
Inherited from task 1 (source task, read-only): Edge 158.0.4370.61 vs Chrome 158.0.8127.107, the 39 Edge-only edge:// hosts, and that none is reachable from web content.
1. Confirm how a page enters Immersive Reader in this build (address-bar button / F9 / direct read:// URL) and what makes a page eligible (article-like markup). Build one eligible baseline article page.
2. Script/HTML injection: serve article variants that carry hostile markup inside the readable content: script tags, inline event handlers, javascript: and data: links, SVG and MathML with scripts or foreignObject, srcdoc iframes, object/embed, form actions, meta refresh, base href, CSS (expressions, url(), @import), template/noscript tricks, mutation-XSS style nested markup, unusual encodings. For each, check in Immersive Reader whether any script runs in the read:// origin (alert hook, console, network beacon to 127.0.0.1:18080/beacon) and what the sanitized DOM keeps.
3. Privilege of the read:// origin: if anything executes there, check what it can reach (other read:// pages, edge:// pages, cross-origin fetch, cookies/storage of the original site).
4. Spoofing: check whether the URL/title/site name shown by the reader view (address bar, header, attribution) can be made to show a different origin than the page actually loaded (redirects, title/og:site_name/canonical/author metadata, very long or IDN hostnames, about:blank or data: tricks).
If Immersive Reader is not available in Edge for Linux (no read:// handling, no reader button for an article page), record that verbatim and end the task without drifting to other features.
Success: a table of each variant with result (sanitized / rendered / executed / spoofed). A finding only for script execution in read://, access from read:// to data it should not have, or a convincing origin spoof in the reader UI, with PoC."""),
}
t = tasks.get(sys.argv[1])
if t is None:
    sys.exit("unknown task number: use 1 or 2")
print(json.dumps({
  "name": t["name"],
  "description": t["desc"],
  "goal": t["goal"] + "\n" + common,
  "timeout_seconds": 5400,
  "seed_first_intent": True,
  "coverage_enabled": False,
  **({"source_task_ids": [x for x in os.environ.get("SOURCE_TASKS","").split(",") if x]} if os.environ.get("SOURCE_TASKS") else {}),
}))
EOF
)"

RESP="$(curl -sS -X POST "$URL/api/tasks" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$BODY")"
ID="$(printf %s "$RESP" | python3 -c 'import json,sys
try: d=json.load(sys.stdin); print(d.get("id") or "")
except Exception: print("")')"
if [ -n "$ID" ]; then
  echo "[+] task created: $ID"
  echo "    $URL/function/tasks/detail?id=$ID"
else
  echo "task creation failed: $RESP" >&2
  exit 1
fi
