#!/usr/bin/env bash
# Three-node secure peer-to-peer demonstration on Docker Compose.
#   scripts/gen-certs.sh          # once
#   scripts/demo-cw2.sh           # builds, runs the acceptance flow, leaves the stack running
#   docker compose down -v        # clean up afterwards
# Set BUILD=0 to reuse an existing p2pfs-node:dev image.
set -uo pipefail
cd "$(dirname "$0")/.."
[ -f certs/ca.pem ] || { echo "run scripts/gen-certs.sh first"; exit 1; }

CTL="go -C source run ./cmd/p2pctl"
R=$($CTL token -signing-key ../certs/jwt-signing-key.pem -role reader -sub demo)
W=$($CTL token -signing-key ../certs/jwt-signing-key.pem -role writer -sub demo)
api() { local port=$1; shift; curl -s --cacert certs/ca.pem -H "Authorization: Bearer $R" "https://localhost:$port$*"; }
upload() { curl -s --cacert certs/ca.pem -H "Authorization: Bearer $W" -H 'Content-Type: application/octet-stream' -X PUT --data-binary "$3" "https://localhost:$1/v1/files/$2"; }
sha_on() { api "$1" "/v1/files/$2" | sed -n 's/.*"sha256": "\([0-9a-f]*\)".*/\1/p'; }
peers_on() { api "$1" /v1/peers | grep -o '"id": "node[0-9]"' | tr -d '"' | awk '{print $2}' | sort | tr '\n' ' '; }
wait_until() { local what=$1 tries=$2; shift 2; for _ in $(seq 1 "$tries"); do eval "$@" && { echo "   ok: $what"; return 0; }; sleep 0.5; done; echo "   TIMEOUT: $what"; return 1; }
step() { printf '\n\033[1m== %s\033[0m\n' "$1"; }

step "0. Start three nodes"
if [ "${BUILD:-1}" = 1 ]; then docker compose up -d --build 2>&1 | tail -n 3; else docker compose up -d --no-build 2>&1 | tail -n 3; fi
wait_until "all containers healthy" 60 '[ "$(docker compose ps -q | while read -r id; do docker inspect -f "{{if .State.Health}}{{.State.Health.Status}}{{end}}" "$id"; done | grep -c healthy)" = 3 ]'
docker compose ps

step "1. Discovery: each node learns the other two through gossip"
wait_until "full membership" 30 '[ "$(peers_on 8081)" = "node2 node3 " ] && [ "$(peers_on 8082)" = "node1 node3 " ] && [ "$(peers_on 8083)" = "node1 node2 " ]'
for p in 8081 8082 8083; do echo "   :$p sees: $(peers_on $p)"; done

step "2. Authenticated upload to node1, secure transfer to node2 and node3"
upload 8081 report.txt "quarterly synthetic numbers" | grep -E '"name"|"sha256"'
EXP=$(sha_on 8081 report.txt)
wait_until "report.txt replicated with identical SHA-256" 30 '[ "$(sha_on 8082 report.txt)" = "$EXP" ] && [ "$(sha_on 8083 report.txt)" = "$EXP" ]'
for p in 8082 8083; do
  got=$(curl -s --cacert certs/ca.pem -H "Authorization: Bearer $R" "https://localhost:$p/v1/files/report.txt/content" | sha256sum | cut -c1-64)
  echo "   :$p content sha256 $got $( [ "$got" = "$EXP" ] && echo '(matches)' )"
done

step "3. Conflict: different content under one name on node2 and node3"
upload 8082 shared.txt "edit made on node2" >/dev/null & upload 8083 shared.txt "edit made on node3" >/dev/null; wait
wait_until "all three converge on one version" 30 '[ -n "$(sha_on 8081 shared.txt)" ] && [ "$(sha_on 8081 shared.txt)" = "$(sha_on 8082 shared.txt)" ] && [ "$(sha_on 8082 shared.txt)" = "$(sha_on 8083 shared.txt)" ]'
echo "   winner sha256: $(sha_on 8081 shared.txt) (rule: newest updatedAt, then greater SHA-256)"

step "4. Failure: stop node3; node1 and node2 expire it"
docker compose stop node3 >/dev/null 2>&1
wait_until "node3 expired everywhere" 30 '[ "$(peers_on 8081)" = "node2 " ] && [ "$(peers_on 8082)" = "node1 " ]'
upload 8082 while-down.txt "written while node3 was offline" >/dev/null
MISSED=$(sha_on 8082 while-down.txt)
echo "   uploaded while-down.txt to node2"

step "5. Recovery: restart node3; it re-announces, rejoins and catches up"
docker compose start node3 >/dev/null 2>&1
wait_until "node3 back in membership" 60 '[ "$(peers_on 8081)" = "node2 node3 " ] && [ "$(peers_on 8083)" = "node1 node2 " ]'
wait_until "node3 has the file it missed" 30 '[ "$(sha_on 8083 while-down.txt)" = "$MISSED" ]'

step "6. Rejections (bounded, explicit errors)"
printf '   no token on write:        '; curl -s -o /dev/null -w '%{http_code}\n' --cacert certs/ca.pem -X PUT --data-binary x -H 'Content-Type: application/octet-stream' https://localhost:8081/v1/files/x.txt
printf '   reader token on write:    '; curl -s -o /dev/null -w '%{http_code}\n' --cacert certs/ca.pem -H "Authorization: Bearer $R" -X PUT --data-binary x -H 'Content-Type: application/octet-stream' https://localhost:8081/v1/files/x.txt
printf '   wrong hash on upload:     '; curl -s -o /dev/null -w '%{http_code}\n' --cacert certs/ca.pem -H "Authorization: Bearer $W" -H "X-Content-SHA256: $(printf other | sha256sum | cut -c1-64)" -X PUT --data-binary data -H 'Content-Type: application/octet-stream' https://localhost:8081/v1/files/y.txt
printf '   unsafe name:              '; curl -s -o /dev/null -w '%{http_code}\n' --cacert certs/ca.pem -H "Authorization: Bearer $W" -X PUT --data-binary x -H 'Content-Type: application/octet-stream' https://localhost:8081/v1/files/.env

step "7. Diagnostics from node3"
api 8083 /v1/diagnostics | grep -E '"(peers|files|published|dropped|rounds|failedExchanges|fetched|failed|upToDate|conflictsResolvedForRemote)"' | sed 's/^/   /'

step "8. Log excerpt (node3: rejoin and sync)"
docker compose logs --no-log-prefix node3 2>/dev/null | grep -E 'peer joined|file synced|conflict' | tail -6 | cut -c1-200 | sed 's/^/   /'
echo; echo "Stack left running. Stop with: docker compose down   (add -v to delete data)"
