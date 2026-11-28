#!/usr/bin/env bash
# One-time: creates the "turflet" project and its notification types on this NotifyKit.
# Prints the server key (→ traffy's NOTIFYKIT_API_KEY) and management key (→ providers). Shown ONCE.
#
#   NOTIFYKIT_URL=https://notify.yourdomain.com ./deployments/home/setup-turflet.sh
set -euo pipefail
cd "$(dirname "$0")/.."
set -a; . ./.env; set +a
API="${NOTIFYKIT_URL:-http://localhost:8080}/api/v1"
J='Content-Type: application/json'

resp=$(curl -fsS -X POST "$API/platform/projects" -H "Authorization: Bearer $NOTIFYKIT_PLATFORM_TOKEN" -H "$J" \
  -d '{"slug":"turflet","name":"Turflet"}')
read -r SERVER_KEY MANAGEMENT_KEY < <(python3 -c 'import json,sys;d=json.load(sys.stdin)["data"]
def s(k): v=d[k]; return v["secret"] if isinstance(v,dict) else v
print(s("server_key"), s("management_key"))' <<<"$resp")

curl -fsS -X PUT "$API/project/types" -H "Authorization: Bearer $MANAGEMENT_KEY" -H "$J" -d '{"types":[
  {"type":"LOGIN_CODE","category":"SECURITY","mandatory":true},
  {"type":"BOOKING","category":"TRANSACTIONAL","mandatory":false},
  {"type":"MATCH","category":"TRANSACTIONAL","mandatory":false},
  {"type":"SYSTEM","category":"TRANSACTIONAL","mandatory":false},
  {"type":"OFFER","category":"MARKETING","mandatory":false}]}' >/dev/null

cat <<OUT

Turflet project created. Save these now (they are not shown again):

  SERVER_KEY     = $SERVER_KEY      → traffy backend env NOTIFYKIT_API_KEY
  MANAGEMENT_KEY = $MANAGEMENT_KEY  → keep for provider setup / key rotation

Next: configure providers with that management key:
  MANAGEMENT_KEY=… NOTIFYKIT_URL=… ./deployments/local/providers.sh brevo
  MANAGEMENT_KEY=… NOTIFYKIT_URL=… ./deployments/local/providers.sh firebase /path/to/service-account.json
OUT
