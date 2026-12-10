#!/usr/bin/env bash
# One-shot: from a cold machine to an ARTEX hunt task running against an
# Intigriti in-scope host. Brings up Postgres (Docker), starts the locally built
# ARTEX in the background, waits until it is healthy, configures the required
# identification header + a <=5 req/s rate cap, sets planner=Mythos / worker=Sonnet,
# and creates an open-ended scoped task.
#
#   scripts/hunt-intigriti.sh <intigriti-username> [in-scope-host]
#   e.g. scripts/hunt-intigriti.sh alice www.libelle.nl
#
# Logs:   local/artex.log       Stop ARTEX: scripts/stop-intigriti.sh (or kill the pid in local/artex.pid)
# Only test hosts you are authorized to test. Scope, rate and header rules are
# enforced in the task; keep them.
set -euo pipefail
cd "$(dirname "$0")/.."

USER_NAME="${1:?usage: $0 <intigriti-username> [in-scope-host]}"
HOST="${2:-www.libelle.nl}"
ADDR="127.0.0.1:8787"
URL="http://$ADDR"
command -v docker >/dev/null || { echo "docker is required (start Docker Desktop + WSL integration)" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }
[ -x local/artex ] || { echo "local/artex missing: run scripts/build-local.sh first" >&2; exit 1; }

# Password once, reused for the task API call (never written to disk).
read -rsp "ARTEX admin password (user ARTEX): " ARTEX_ADMIN_PASSWORD; echo
export ARTEX_ADMIN_PASSWORD

echo "== 1/5 Postgres =="
docker compose -f docker-compose.yml -f docker-compose.db.yml up -d postgres
PGPORT="${ARTEX_LOCAL_PG_PORT:-55432}"
for i in $(seq 1 60); do
  docker exec "$(docker compose -f docker-compose.yml -f docker-compose.db.yml ps -q postgres)" pg_isready -U "$(grep -E '^POSTGRES_USER=' .env 2>/dev/null | cut -d= -f2- || echo artex)" >/dev/null 2>&1 && { echo "   postgres ready"; break; }
  sleep 1; [ "$i" = 60 ] && { echo "postgres did not become ready" >&2; exit 1; }
done

echo "== 2/5 header + rate into .env =="
# setup-intigriti.sh writes ARTEX_TARGET_HEADERS + ARTEX_NOISE_PROFILE (no task yet).
printf 'n\n' | ./scripts/setup-intigriti.sh "$USER_NAME" "$HOST" >/dev/null
echo "   X-Intigriti-Username=$USER_NAME, noise profile quiet (2 req/s)"

echo "== 3/5 start ARTEX in the background =="
if curl -s -m 2 "$URL/api/health" >/dev/null 2>&1; then
  echo "   ARTEX already running on $ADDR — restart it to pick up the header:"
  echo "   stop it (scripts/stop-intigriti.sh) and re-run this script."
  exit 1
fi
nohup ./scripts/run-local.sh >> local/artex.log 2>&1 &
echo $! > local/artex.pid
echo "   pid $(cat local/artex.pid), logs: local/artex.log"
for i in $(seq 1 90); do
  curl -s -m 2 "$URL/api/health" | grep -q '"ok":true' && { echo "   ARTEX healthy"; break; }
  sleep 1; [ "$i" = 90 ] && { echo "ARTEX did not become healthy; see local/artex.log" >&2; exit 1; }
done

echo "== 4/5 models: planner=Mythos(2), worker=Sonnet(1) =="
TOKEN="$(curl -fsS -X POST "$URL/api/auth/login" -H 'Content-Type: application/json' \
  -d "$(python3 -c 'import json,os; print(json.dumps({"username":"ARTEX","password":os.environ["ARTEX_ADMIN_PASSWORD"]}))')" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))')" || { echo "login failed" >&2; exit 1; }
[ -n "$TOKEN" ] || { echo "login failed: no token" >&2; exit 1; }
# Profile 2 = Mythos advisor profile, 1 = Sonnet main (as configured earlier).
curl -s -X PUT "$URL/api/agents/planner/config" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"llm_profile_id":2,"advisor_llm_profile_id":2}' >/dev/null && echo "   planner -> Mythos (advisor Mythos)"
curl -s -X PUT "$URL/api/agents/worker/config" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"llm_profile_id":1,"advisor_llm_profile_id":2}' >/dev/null && echo "   worker -> Sonnet (advisor Mythos)"

echo "== 5/5 create the open-ended hunt task =="
AUTO_YES=1 ./scripts/setup-intigriti.sh "$USER_NAME" "$HOST"

echo
echo "Running. Watch the agent: $URL/function/tasks/"
echo "Tail server logs:  tail -f local/artex.log"
echo "Stop everything:   scripts/stop-intigriti.sh"
