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

read -rp "Create the scoped task now? (the server must already be restarted) [y/N] " OK
[ "$OK" = y ] || [ "$OK" = Y ] || { echo "Set up only. Re-run with the server restarted to create the task."; exit 0; }

read -rsp "ARTEX admin password (user ARTEX): " PASS; echo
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
goal = f"""Authorized Intigriti bug-bounty testing of https://{host}/ (DPG Media / Libelle program). Scope is exactly the host {host}. Out of scope, DO NOT touch: the paths /inloggen, /login, /registreren, /service on libelle.nl, the subdomain actie.libelle.nl, and any SaaS application. Anything not {host} must go through the target gate for approval.

Rules of engagement (hard limits — follow exactly):
- Every request must carry the header X-Intigriti-Username: {user}. ARTEX sets this at the proxy via ARTEX_TARGET_HEADERS; do not strip or override it. If you ever craft a raw request, include this header.
- Rate limit: at most 5 requests/second total. The noise profile is set to 'quiet' (2 req/s). Do not parallelize to exceed this.
- Non-destructive only: no DoS, no brute force, no rate-limit testing, no email bombing, no data modification/deletion. Be careful on features that touch real users (job listings, comments) and anything needing back-end cleanup.
- This program does NOT accept findings produced by automatic scanners and asks for manual, creative testing. Therefore: use this task to MAP the application and RECORD evidence only. Do NOT blast payload lists. For each candidate issue, write down the exact manual reproduction steps and the request/response as a fact; the human operator will verify and submit it manually.

Focus (impact-based, per the program's severity guide): access control / IDOR (note: UUID IDORs are low unless you can enumerate/guess them), stored and reflected XSS (not self-XSS), SQL injection, path traversal, authentication bypass (vertical/lateral), SSRF with real business impact, CSRF with significant impact.

Known/out-of-scope (do not report): paywall bypass, open redirects in privacy-consent endpoints, missing headers/cookie flags, self-XSS, username/email enumeration, rate-limit issues, banner/version disclosure, CORS on non-sensitive endpoints, clickjacking without impact, best-practices violations.

Shared-codebase note: {host} shares code with other DPG sites (Algemeen Dagblad, Volkskrant, Parool, Humo, Trouw, De Morgen). An issue already found on another DPG site is a duplicate; prefer issues specific to this asset or clearly novel.

Success: a mapped attack surface (assets, endpoints, parameters, auth flows) and, for each candidate finding, a fact with the affected URL/parameter, the manual reproduction steps, the real request/response, the concrete attack scenario and impact, and a severity estimate — ready for the operator to verify and submit manually. No automated payload sweeps."""
body = {
  "name": f"Intigriti: {host}",
  "description": f"Authorized Intigriti testing of {host}: scoped mapping + evidence, rate<=5rps, X-Intigriti-Username header, manual confirmation before submit.",
  "goal": goal,
  "timeout_seconds": 4 * 3600,
  "target_gate": True,
  "plan_quiet_mode": True,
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
