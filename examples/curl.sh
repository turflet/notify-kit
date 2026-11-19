#!/usr/bin/env sh
# End-to-end with curl. Requires: NOTIFYKIT_URL, NOTIFYKIT_PLATFORM_TOKEN (operator).
set -eu
U=${NOTIFYKIT_URL:-http://localhost:8080}

# 1. Operator registers a project → management key + server key (shown once).
curl -sf -X POST "$U/api/v1/platform/projects" -H "Authorization: Bearer $NOTIFYKIT_PLATFORM_TOKEN" \
  -d '{"slug":"turf-app","name":"Turf Booking"}' > project.json
MGMT=$(python3 -c "import json;print(json.load(open('project.json'))['data']['management_key']['secret'])")
SERVER=$(python3 -c "import json;print(json.load(open('project.json'))['data']['server_key']['secret'])")

# 2. Project admin configures ITS OWN email provider (management key).
curl -sf -X PUT "$U/api/v1/project/providers/email" -H "Authorization: Bearer $MGMT" -d '{
  "provider":"BREVO_SMTP",
  "settings":{"username":"your-brevo-login","from_email":"no-reply@turf.example.com","from_name":"Turf"},
  "credentials":{"password":"your-brevo-smtp-key"}}'
curl -sf -X POST "$U/api/v1/project/providers/email/test" -H "Authorization: Bearer $MGMT"

# 3. Backend sends (server key).
curl -sf -X POST "$U/api/v1/notifications" -H "Authorization: Bearer $SERVER" \
  -H "Idempotency-Key: booking-42-confirmed" -d '{
  "type":"ORDER_CREATED","title":"Booking confirmed","body":"Slot 6pm","html_body":"<p>Slot 6pm</p>",
  "channels":["EMAIL"],"recipients":[{"external_user_id":"user_123","email":"user@example.com"}]}'
