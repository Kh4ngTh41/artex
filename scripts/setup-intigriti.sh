#!/usr/bin/env bash
# Configures ARTEX for an Intigriti bug-bounty program and (optionally) creates a
# scoped task. Writes the required identification header and a rate cap into .env
# so the next `scripts/run-local.sh` applies them to ALL target traffic.
#
#   scripts/setup-intigriti.sh <intigriti-username> [in-scope-host]
#   e.g. scripts/setup-intigriti.sh alice www.libelle.nl
#
# RULES THIS ENFORCES (Libelle/DPG program, read the program page yourself):
# - X-Intigriti-Username: <username>  on every request (required; set at the proxy).
# - Rate <= 5 req/s: noise profile "quiet" (2 req/s).
# - Scope: only the given host; the target gate holds anything else for approval.
# IMPORTANT, NOT ENFORCEABLE BY A SCRIPT: this program says it does NOT accept
# submissions found with automatic scanners and asks you to test manually. Use
# ARTEX to understand the app and record evidence; confirm and submit findings
# yourself, manually. Out-of-scope paths (/inloggen,/login,/registreren,/service)
# and actie.libelle.nl must not be tested.
set -euo pipefail
cd "$(dirname "$0")/.."

USER_NAME="${1:?usage: $0 <intigriti-username> [in-scope-host]}"
HOST="${2:-www.libelle.nl}"
URL="${ARTEX_URL:-http://127.0.0.1:8787}"
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }

# 1. Write the header + rate into .env (idempotent: replace any existing lines).
HEADERS_JSON="$(python3 -c 'import json,sys; print(json.dumps({"X-Intigriti-Username": sys.argv[1]}))' "$USER_NAME")"
touch .env
tmp="$(mktemp)"
grep -vE '^(ARTEX_TARGET_HEADERS|ARTEX_NOISE_PROFILE)=' .env > "$tmp" || true
{
  echo "ARTEX_TARGET_HEADERS=$HEADERS_JSON"
  echo "ARTEX_NOISE_PROFILE=quiet"
} >> "$tmp"
mv "$tmp" .env
echo "[+] .env updated:"
echo "    ARTEX_TARGET_HEADERS=$HEADERS_JSON"
echo "    ARTEX_NOISE_PROFILE=quiet   (2 req/s, under the 5 req/s cap)"
echo
echo "[!] Restart ARTEX so the proxy picks these up:  Ctrl+C, then scripts/run-local.sh"
echo

# Non-interactive when AUTO_YES=1 (orchestrated by hunt-intigriti.sh).
if [ "${AUTO_YES:-0}" != 1 ]; then
  read -rp "Create the scoped task now? (the server must already be restarted) [y/N] " OK
  [ "$OK" = y ] || [ "$OK" = Y ] || { echo "Set up only. Re-run with the server restarted to create the task."; exit 0; }
fi

# Password from ARTEX_ADMIN_PASSWORD if set, else prompt.
if [ -n "${ARTEX_ADMIN_PASSWORD:-}" ]; then PASS="$ARTEX_ADMIN_PASSWORD"; else read -rsp "ARTEX admin password (user ARTEX): " PASS; echo; fi
LOGIN="$(python3 -c 'import json,sys; print(json.dumps({"username":"ARTEX","password":sys.argv[1]}))' "$PASS")"
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' -d "$LOGIN" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))')" \
  || { echo "login failed: check the password" >&2; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token returned" >&2; exit 1; }

# Warn if the running server is not actually sending the header yet.
echo "[i] If you have not restarted run-local.sh since the .env change, STOP and restart it;"
echo "    otherwise the required header will be missing from the traffic."

BODY="$(python3 - "$HOST" "$USER_NAME" <<'EOF'
import json, sys
host, user = sys.argv[1], sys.argv[2]
goal = f"""Authorized Intigriti bug-bounty security test of https://{host}/ (DPG Media / Libelle program). Scope is exactly the host {host}. Out of scope, DO NOT touch under any circumstances: the paths /inloggen, /login, /registreren, /service on libelle.nl, the subdomain actie.libelle.nl, and any SaaS application. Anything that is not {host} must be sent to the target gate for operator approval, never tested directly.

Rules of engagement (HARD limits — never break these):
- Every request must carry the header X-Intigriti-Username: {user}. ARTEX sets this at the proxy via ARTEX_TARGET_HEADERS; never strip or override it, and include it on any raw request you craft.
- Rate limit: at most 5 requests/second total. The noise profile is 'quiet' (2 req/s). Do NOT parallelize or loop in a way that exceeds 5 req/s.
- Non-destructive ONLY: no DoS, no load/stress testing, no password brute force, no rate-limit/lockout testing, no email bombing, no mass automated payload floods, no data modification or deletion. Be especially careful on features that touch real users (comments, job listings, forms) and anything that would need back-end cleanup.
- Operator note (not a limit on testing): this program does not accept findings produced by automatic scanners. Active testing within the limits above is allowed; the operator accepts that some findings may be rejected and decides what to submit manually.

Objective: actively and thoroughly test the in-scope surface and find as many real, impactful vulnerabilities as possible. Do NOT stop after the first finding — this is an open-ended hunt with no fixed end. After recording a finding, move on to the next endpoint/parameter/feature and keep going; re-crawl and revisit as the app state changes.

Methodology: map the app (crawl, robots.txt, sitemap, JS files, API endpoints, parameters, auth/session flows, roles) and record assets; then test impact-first: access control / IDOR (UUID IDORs are low unless you show enumeration/guessing or non-random UUIDs), stored and reflected/DOM XSS (not self-XSS), SQL injection, path traversal / local file disclosure, authentication bypass (vertical and lateral), SSRF with real business impact (blind SSRF/pingbacks alone do not count), CSRF with significant impact, server misconfiguration and exposed sensitive files. Verify each candidate with the least intrusive proof and record a finding with the exact request/response, reproduction steps, attack scenario, impact and a severity estimate.

Do NOT report (known/out-of-scope): paywall bypass, open redirects in privacy-consent endpoints, missing security headers/cookie flags, self-XSS, username/email enumeration, rate-limit presence/absence, banner/version disclosure, CORS on non-sensitive endpoints, clickjacking without impact, best-practices violations, reverse tabnabbing, CSV injection, blind SSRF without impact.

Shared-codebase note: {host} shares code with other DPG sites (Algemeen Dagblad, Volkskrant, Parool, Humo, Trouw, De Morgen); an issue already found on another DPG site is a duplicate, so prefer issues specific to this asset or clearly novel.

Success is continuous: keep the attack surface mapped and keep producing well-evidenced findings until the operator stops the task."""
body = {
  "name": f"Intigriti: {host}",
  "description": f"Authorized Intigriti testing of {host}: open-ended active hunt, rate<=5rps, X-Intigriti-Username header, non-destructive, scoped.",
  "goal": goal,
  "timeout_seconds": 0,
  "target_gate": True,
  "plan_quiet_mode": False,
  "intercept_rules": [{"enabled": True, "action": "allow", "kind": "exact_domain", "pattern": host,
                       "note": "Intigriti in-scope host"}],
}
print(json.dumps(body))
EOF
)"

RESP="$(curl -sS -X POST "$URL/api/tasks" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$BODY")"
ID="$(printf %s "$RESP" | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("id") or "")
except Exception: print("")')"
if [ -n "$ID" ]; then
  echo "[+] task created: $ID"
  echo "    $URL/function/tasks/detail?id=$ID"
else
  echo "task creation failed: $RESP" >&2
  exit 1
fi
