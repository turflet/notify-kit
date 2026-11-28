#!/usr/bin/env bash
# Configure and test providers for the local-test project, and send test notifications.
# Uses MANAGEMENT_KEY / SERVER_KEY / NOTIFYKIT_URL from the environment, else from the repo's .env.
# Secrets are typed at a hidden prompt.
#
#   ./deployments/local/providers.sh brevo                 configure + verify Brevo SMTP
#   ./deployments/local/providers.sh firebase <sa.json>    configure + verify Firebase (service account file)
#   ./deployments/local/providers.sh send-email <to>       send a test email
#   ./deployments/local/providers.sh send-push <fcm-token> register a device and send a test push
#   ./deployments/local/providers.sh status                latest deliveries
set -euo pipefail
cd "$(dirname "$0")/../.."
if [[ -z "${MANAGEMENT_KEY:-}" && -f .env ]]; then set -a; . ./.env; set +a; fi
API="${NOTIFYKIT_URL:-http://localhost:8080}/api/v1"
J='Content-Type: application/json'

case "${1:-}" in
brevo)
  read -rp  "Brevo SMTP login (e.g. 9a1b2c001@smtp-brevo.com): " login
  read -rsp "Brevo SMTP key (xsmtpsib-…, hidden): " key; echo
  read -rp  "Verified sender email: " from
  read -rp  "Sender name [NotifyKit Local]: " name; name="${name:-NotifyKit Local}"
  body=$(LOGIN="$login" KEY="$key" FROM="$from" NAME="$name" python3 -c 'import json,os;print(json.dumps({"provider":"BREVO_SMTP","enabled":True,
    "settings":{"username":os.environ["LOGIN"],"from_email":os.environ["FROM"],"from_name":os.environ["NAME"]},
    "credentials":{"password":os.environ["KEY"]}}))')
  curl -s -X PUT "$API/project/providers/email" -H "Authorization: Bearer $MANAGEMENT_KEY" -H "$J" -d "$body"; echo
  echo "verifying…"
  curl -s -X POST "$API/project/providers/email/test" -H "Authorization: Bearer $MANAGEMENT_KEY"; echo
  ;;
firebase)
  sa="${2:?usage: providers.sh firebase <service-account.json>}"
  body=$(python3 -c 'import json,sys;sa=json.load(open(sys.argv[1]));print(json.dumps({"provider":"FIREBASE_FCM","enabled":True,
    "settings":{"firebase_project_id":sa["project_id"]},"credentials":{"service_account_json":sa}}))' "$sa")
  curl -s -X PUT "$API/project/providers/push" -H "Authorization: Bearer $MANAGEMENT_KEY" -H "$J" -d "$body"; echo
  echo "verifying…"
  curl -s -X POST "$API/project/providers/push/test" -H "Authorization: Bearer $MANAGEMENT_KEY"; echo
  ;;
send-email)
  to="${2:?usage: providers.sh send-email <to-address>}"
  curl -s -X POST "$API/notifications" -H "Authorization: Bearer $SERVER_KEY" -H "$J" -H "Idempotency-Key: local-$(date +%s)" \
    -d "{\"type\":\"ORDER_CREATED\",\"title\":\"NotifyKit test\",\"body\":\"It works!\",\"html_body\":\"<p>It <b>works</b>!</p>\",
         \"channels\":[\"EMAIL\"],\"recipients\":[{\"external_user_id\":\"local-user\",\"email\":\"$to\",\"name\":\"Local User\"}]}"; echo
  ;;
send-push)
  token="${2:?usage: providers.sh send-push <fcm-device-token>}"
  curl -s -X POST "$API/users/local-user/devices" -H "Authorization: Bearer $SERVER_KEY" -H "$J" \
    -d "{\"fcm_token\":\"$token\",\"platform\":\"WEB\"}"; echo
  curl -s -X POST "$API/notifications" -H "Authorization: Bearer $SERVER_KEY" -H "$J" -H "Idempotency-Key: local-push-$(date +%s)" \
    -d '{"type":"ORDER_CREATED","title":"NotifyKit test","body":"Push works!","channels":["PUSH"],
         "recipients":[{"external_user_id":"local-user"}]}'; echo
  ;;
status)
  psql "${DATABASE_URL}" -c "select d.created_at::time(0), d.channel, d.status, a.error_code, left(a.error_message,80) as error
    from notification_deliveries d left join notification_delivery_attempts a on a.delivery_id=d.id
    order by d.created_at desc limit 10"
  ;;
*) sed -n 2,10p "$0"; exit 1 ;;
esac
