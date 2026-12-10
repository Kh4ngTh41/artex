#!/usr/bin/env bash
# Attaches authorized test-account session cookies to the Zimmo task as an
# encrypted kind=credentials project document. The worker reads it with the
# read_project_doc tool (credentials docs never enter the prompt digest) and
# loads the cookies into its real browser (playwright-cli), which is forced
# through ARTEX's recording proxy — so the authenticated traffic is captured
# and scoped/rate-capped like everything else. No Burp needed.
#
# Secrets handling: this script contains NO cookie values. You paste your two
# accounts' cookie strings (exactly as copied from your browser devtools) into:
#     local/secrets/zimmo-A.cookie     (primary account: kh4ng_th41@intigriti.me)
#     local/secrets/zimmo-B.cookie     (second account: kh4ng_th41+1@intigriti.me)   [optional]
# Those files live under local/ (git-ignored). The script parses jwt / refresh /
# cf_clearance out of them so a 900-char token is never hand-copied.
#
#   # 1) paste account A's full cookie string:
#   #    $EDITOR local/secrets/zimmo-A.cookie     (or: pbpaste > ..., or just paste+save)
#   # 2) (optional) account B into local/secrets/zimmo-B.cookie
#   # 3) run, passing the EXACT browser User-Agent that earned cf_clearance:
#   scripts/attach-zimmo-creds.sh "Mozilla/5.0 (...) Chrome/XXX ..."
#
# cf_clearance is bound to that User-Agent (and your IP); the worker launches the
# browser with it so Cloudflare keeps the clearance valid.
set -euo pipefail
cd "$(dirname "$0")/.."
URL="${ARTEX_URL:-http://127.0.0.1:8787}"
UA="${1:-${ZIMMO_UA:-}}"
SECRETS="local/secrets"
A="$SECRETS/zimmo-A.cookie"
B="$SECRETS/zimmo-B.cookie"
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }
mkdir -p "$SECRETS"; chmod 700 "$SECRETS"

[ -s "$A" ] || { cat >&2 <<EOF
Missing $A
Paste account A's FULL cookie string into it (the 'cf_clearance=...; jwt=...; refresh=...' line
you copied from the browser). Example:
    printf '%s' 'PASTE_THE_WHOLE_COOKIE_STRING_HERE' > $A
Then re-run this script. Optionally also create $B for the +1 account.
EOF
exit 1; }
[ -n "$UA" ] || { echo "Pass your browser User-Agent as arg 1 (cf_clearance is bound to it), e.g.:" >&2
  echo "  scripts/attach-zimmo-creds.sh \"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/XXX Safari/537.36\"" >&2; exit 1; }

curl -s -m 3 "$URL/api/health" | grep -q '"ok":true' \
  || { echo "ARTEX is not running on $URL — start it first (scripts/hunt-intigriti.sh ...)" >&2; exit 1; }

# Pull one cookie value out of a pasted cookie string (name=value; name=value...).
ckval() { grep -oE "(^|[;[:space:]])$2=[^;[:space:]]+" "$1" | tail -1 | sed -E "s/.*$2=//"; }
A_JWT="$(ckval "$A" jwt)"; A_REF="$(ckval "$A" refresh)"; A_CF="$(ckval "$A" cf_clearance)"
[ -n "$A_JWT" ] || { echo "no jwt= found in $A" >&2; exit 1; }
if [ -s "$B" ]; then B_JWT="$(ckval "$B" jwt)"; B_REF="$(ckval "$B" refresh)"; B_CF="$(ckval "$B" cf_clearance)"; else B_JWT=""; fi

# Build the credentials document (safety rules + how to load the cookies).
CRED="$(mktemp "$SECRETS/zimmo-creds.XXXXXX.md")"; chmod 600 "$CRED"
{
cat <<EOF
# Zimmo.be authorized test accounts (operator-owned)

These are the operator's OWN test accounts on www.zimmo.be, registered with the
operator's @intigriti.me alias for the Intigriti bug-bounty program. Use them
ONLY against the in-scope host www.zimmo.be, and only for this task.

## How to use (worker)
1. Launch the browser (playwright-cli) with this exact User-Agent so Cloudflare
   keeps cf_clearance valid:
   USER-AGENT: $UA
2. Set these cookies, then navigate to https://www.zimmo.be/ and confirm you are
   logged in (account menu present). cf_clearance is domain .zimmo.be; jwt and
   refresh are host www.zimmo.be.
3. All browser traffic is recorded by the proxy automatically — no extra capture
   tool is needed.

## Account A (primary) — kh4ng_th41@intigriti.me
- cf_clearance=$A_CF
- jwt=$A_JWT
- refresh=$A_REF
EOF
if [ -n "$B_JWT" ]; then cat <<EOF

## Account B (second identity, for access-control / IDOR) — kh4ng_th41+1@intigriti.me
- cf_clearance=${B_CF:-$A_CF}
- jwt=$B_JWT
- refresh=$B_REF
EOF
fi
cat <<'EOF'

## Hard rules (authorized but constrained)
- jwt expires ~19h after it was issued; refresh is valid ~30 days. On a 401,
  renew via the `refresh` cookie flow (the site's own refresh endpoint). If auth
  cannot be renewed, STOP authenticated testing and report — do NOT register new
  accounts (3-account cap) and do NOT guess/brute-force logins.
- On any Cloudflare challenge or HTTP 403, STOP and report. Do not try to bypass
  Cloudflare.
- Both accounts are the operator's own. Cross-account / IDOR tests are only
  between these two accounts, never against any other real user.
- NEVER submit anything that reaches a broker, owner, or other user: contact or
  visit requests, and especially the real-estate agency review form step 2
  ("Schrijf een review" / "Écrire un avis"). Step 1 may be inspected; never send.
- NEVER publish a property listing. Do not send e-mails through the contact form.
- Write only to your own account's data; clean up anything you create.
- Collect only what proves a finding; never change or delete other data.
EOF
} > "$CRED"

# Find the Zimmo task id.
if [ -n "${ARTEX_ADMIN_PASSWORD:-}" ]; then PASS="$ARTEX_ADMIN_PASSWORD"; else read -rsp "ARTEX admin password (user ARTEX): " PASS; echo; fi
LOGIN="$(python3 -c 'import json,sys; print(json.dumps({"username":"ARTEX","password":sys.argv[1]}))' "$PASS")"
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' -d "$LOGIN" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))')" || { echo "login failed" >&2; rm -f "$CRED"; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token" >&2; rm -f "$CRED"; exit 1; }
TID="$(curl -fsS "$URL/api/tasks" -H "Authorization: Bearer $TOKEN" | python3 -c '
import json,sys
tasks=json.load(sys.stdin)
tasks=tasks.get("tasks",tasks) if isinstance(tasks,dict) else tasks
ids=[t.get("id") for t in tasks if str(t.get("name",""))=="Intigriti: www.zimmo.be"]
print(max(ids) if ids else "")')"
[ -n "$TID" ] || { echo "No task named 'Intigriti: www.zimmo.be' — run scripts/create-zimmo-task.sh first." >&2; rm -f "$CRED"; exit 1; }

RESP="$(curl -sS -X POST "$URL/api/tasks/$TID/project-docs" -H "Authorization: Bearer $TOKEN" \
  -F "kind=credentials" -F "file=@$CRED;type=text/markdown;filename=zimmo-credentials.md")"
rm -f "$CRED"   # the plaintext temp doc; the server stored it encrypted
echo "$RESP" | python3 -c 'import json,sys
try:
  d=json.load(sys.stdin); doc=d.get("doc",d)
  print("[+] credentials attached to task '"$TID"': doc id",doc.get("id"),"chars",doc.get("chars"),"truncated",doc.get("truncated"))
except Exception: print("attach response:",sys.stdin.read())' <<<"$RESP"
echo "    The worker reads it with read_project_doc and loads the cookies into its browser."