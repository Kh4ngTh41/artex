#!/usr/bin/env bash
# Adds a SECOND, parallel Intigriti hunt task (Mediahuis / Zimmo.be) on the
# ARTEX instance that hunt-intigriti.sh already started. It does NOT restart the
# server or touch .env: ARTEX runs tasks concurrently, each with its own scope
# (target gate + allow rule). The global 'quiet' profile (2 req/s) already
# satisfies Zimmo's <=3 req/s cap.
#
#   scripts/create-zimmo-task.sh            # ARTEX must be running
#
# Program notes (read the program page yourself — https://app.intigriti.com):
# - Rate: max 3 req/s (quiet=2 req/s satisfies it). No required request header.
# - Use ONLY your intigriti.me email for any account you register (max 3).
# - Scope: www.zimmo.be/*  — OUT of scope: /blog and /international.
# - HARD: do not complete/send real-estate agency reviews (step 2 reaches real
#   brokers); do not send e-mails through the contact form; clean up test data;
#   never change or delete data; collect only what proves a finding.
# - No automatic scanners accepted; the operator confirms and submits manually.
set -euo pipefail
cd "$(dirname "$0")/.."
URL="${ARTEX_URL:-http://127.0.0.1:8787}"
HOST="www.zimmo.be"
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }

curl -s -m 3 "$URL/api/health" | grep -q '"ok":true' \
  || { echo "ARTEX is not running on $URL — start it first (scripts/hunt-intigriti.sh ...)" >&2; exit 1; }

if [ -n "${ARTEX_ADMIN_PASSWORD:-}" ]; then PASS="$ARTEX_ADMIN_PASSWORD"; else read -rsp "ARTEX admin password (user ARTEX): " PASS; echo; fi
LOGIN="$(python3 -c 'import json,sys; print(json.dumps({"username":"ARTEX","password":sys.argv[1]}))' "$PASS")"
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' -d "$LOGIN" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))')" \
  || { echo "login failed: check the password" >&2; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token returned" >&2; exit 1; }

BODY="$(python3 - "$HOST" <<'EOF'
import json, sys
host = sys.argv[1]
goal = f"""Authorized Intigriti bug-bounty security test of https://{host}/ (Mediahuis / Zimmo.be program — a Belgian housing site). Scope is exactly the host {host} (www.zimmo.be/*). Out of scope, DO NOT touch under any circumstances: {host}/blog and {host}/international. Anything that is not {host} must be sent to the target gate for operator approval, never tested directly.

Rules of engagement (HARD limits — never break these):
- Rate limit: at most 3 requests/second. The noise profile is 'quiet' (2 req/s). Do NOT parallelize or loop in a way that exceeds 3 req/s.
- Non-destructive ONLY: no DoS/DDoS, no brute force (no dictionary attacks on the login), no rate-limit/lockout testing, no resource-depletion. Do not change or delete any data or system settings. Collect only the information necessary to demonstrate a finding and do not go further (if a small sample proves the issue, stop).
- DO NOT complete or send real-estate agency reviews: the "Schrijf een review" / "Écrire un avis" form on agency detail pages (/nl/vastgoedkantoor/<location>/<slug> and /fr/agence-immobiliere/<location>/<slug>) reaches REAL brokers. You may inspect step 1, but NEVER complete step 2 / submit the review.
- DO NOT send e-mails through the contact form.
- Clean up remnants of your testing (remove any data you submit) and do not interfere with the normal operation of the site or affect other users.
- Operator note (not a limit on testing): this program does not accept findings produced by automatic scanners. Active manual-style testing within the limits above is allowed; the operator accepts that some findings may be rejected and decides what to submit manually.

Objective: actively and thoroughly test the in-scope surface and find as many real, impactful vulnerabilities as possible. Do NOT stop after the first finding — this is an open-ended hunt with no fixed end. After recording a finding, move on to the next endpoint/parameter/feature and keep going; re-crawl and revisit as the app state changes.

Methodology: map the app (crawl, robots.txt, sitemap, JS files, API endpoints, parameters, search/filter, listing detail, saved searches, account area, auth/session flows, roles) and record assets; then test impact-first per the program's severity guide: access control / IDOR (read or write access to other users' or customers' data, financial data), SQL injection, authentication bypass / privilege escalation, stored XSS without user interaction, reflected XSS, CSRF impacting user data, SSRF with proven business impact (DNS pingback alone is NOT sufficient), server misconfiguration and exposed sensitive files/endpoints. Verify each candidate with the least intrusive proof and record a finding with the exact request/response, reproduction steps, attack scenario, impact and a severity estimate.

Do NOT report (explicitly out of scope): pre-auth account takeover / oauth squatting, API key disclosure without proven impact, missing security headers, lack of rate limits / rate-limit bypass, autocomplete on forms, internal IP / version / banner disclosure, descriptive error messages / stack traces, clickjacking, user/other enumeration, self-XSS, XSS not exploitable in a modern browser, issues needing devtools or physical access, weak SSL/TLS, missing secure/HttpOnly flags, email spoofing/SPF/DMARC/DKIM, image metadata, verbose directory listings without sensitive data, CORS on non-sensitive endpoints, reverse tabnabbing, CSV injection, blind SSRF without impact, misconfigured Google/Maps API keys, host header injection without proven impact, session-invalidation issues, hyperlink injection, mixed content, cross-domain referer leakage, request smuggling without proven impact, homograph attacks, XMLRPC enabled, open ports without a PoC, property-listing lifecycle-date disclosure, publicly accessible login panels.

Success is continuous: keep the attack surface mapped and keep producing well-evidenced, impact-based findings until the operator stops the task."""
body = {
  "name": f"Intigriti: {host}",
  "description": f"Authorized Intigriti testing of {host} (Zimmo/Mediahuis): open-ended active hunt, rate<=3rps, non-destructive, no agency-review submission, scoped.",
  "goal": goal,
  "timeout_seconds": 0,
  "target_gate": True,
  "plan_quiet_mode": False,
  "intercept_rules": [{"enabled": True, "action": "allow", "kind": "exact_domain", "pattern": host,
                       "note": "Intigriti in-scope host (www.zimmo.be)"}],
}
print(json.dumps(body))
EOF
)"

RESP="$(curl -sS -X POST "$URL/api/tasks" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$BODY")"
ID="$(printf %s "$RESP" | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("id") or "")
except Exception: print("")')"
if [ -n "$ID" ]; then
  echo "[+] parallel Zimmo task created: $ID"
  echo "    $URL/function/tasks/detail?id=$ID"
  echo "    Runs alongside the Libelle task at <=2 req/s (within Zimmo's 3 req/s cap)."
else
  echo "task creation failed: $RESP" >&2
  exit 1
fi
