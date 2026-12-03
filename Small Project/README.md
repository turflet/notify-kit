# Small Project: a NotifyKit client demo

Small Project is a small web app that uses **NotifyKit as a microservice**. It reaches NotifyKit only through the REST API, the same way any real client project would. It does not import NotifyKit's Go code, does not share a database with it, and NotifyKit never reads this app's users table.

```
 Browser (HTML UI)  ──cookie session──▶  Small Project backend (Node.js)  ──Bearer nk_live_…──▶  NotifyKit API :8080
   no API keys here                       holds the server key + management key                  ├─ PostgreSQL
                                          stores its own users (scrypt hashes)                    ├─ Redis
                                                                                                  └─ workers → Brevo / FCM
```

Every screen shows the NotifyKit calls it made in the **API log** panel: HTTP status, success or error code, error details, `X-Request-ID`, `Idempotent-Replayed`, `Retry-After`, the request body (secrets removed) and the response body.

## Requirements

- **Node.js 20.6 or later.** The app has no npm dependencies, so you never run `npm install`.
- A running **NotifyKit** API, plus at least one worker process. Locally, the API is at `http://localhost:8080`.

## 1. Run NotifyKit

Run these from the NotifyKit repository root, the folder above this one.

```sh
go mod tidy                                   # needed once: go.mod is missing indirect requirements, and both
                                              # `go build` and the Docker build fail with "updates to go.mod needed"
cp deployments/.env.example .env
go run ./cmd/notifykit gen-key                # paste into NOTIFYKIT_API_KEY_PEPPER
go run ./cmd/notifykit gen-key                # paste into NOTIFYKIT_ENCRYPTION_KEY_1
openssl rand -hex 32                          # paste into NOTIFYKIT_PLATFORM_TOKEN
# also set POSTGRES_PASSWORD in .env
docker compose -f deployments/docker-compose.yml --env-file .env up --build
```

**Without Docker:** if PostgreSQL and Redis already run locally, use the binary directly:

```sh
createdb notifykit
export DATABASE_URL="postgres://$USER@localhost:5432/notifykit?sslmode=disable"
export NOTIFYKIT_API_KEY_PEPPER="$(go run ./cmd/notifykit gen-key)"
export NOTIFYKIT_ENCRYPTION_KEYS="1:$(go run ./cmd/notifykit gen-key)"
export NOTIFYKIT_PLATFORM_TOKEN="$(openssl rand -hex 32)"
go run ./cmd/notifykit migrate
go run ./cmd/notifykit serve                  # NOTIFYKIT_ROLE=all: API and workers in one process
```

Check that it is up with `curl http://localhost:8080/readyz`.

## 2. Register Small Project as a NotifyKit project

Only the NotifyKit operator does this step, using the platform token. The response contains two secrets, and **each is shown only once**:

```sh
curl -s -X POST http://localhost:8080/api/v1/platform/projects \
  -H "Authorization: Bearer $NOTIFYKIT_PLATFORM_TOKEN" \
  -d '{"slug":"small-project","name":"Small Project"}' | tee project.json

jq -r '.data.server_key.secret'     project.json   # → NOTIFYKIT_SERVER_KEY
jq -r '.data.management_key.secret' project.json   # → NOTIFYKIT_MANAGEMENT_KEY
rm project.json                                     # don't leave the secrets lying around
```

| Key | Scopes | This app uses it for |
|---|---|---|
| **server key** | `notifications:send/read`, `users:write`, `inbox:*`, `preferences:*`, `devices:write` | user sync, send, status, inbox, preferences, devices |
| **management key** | `providers:manage keys:manage dlq:manage types:manage notifications:read` | Admin tab |

## 3. Configure and start Small Project

```sh
cd "Small Project"
cp .env.example .env        # then fill it in
npm start                   # runs: node --env-file=.env server.js
```

Open **http://localhost:3000**.

| Variable | Default | Meaning |
|---|---|---|
| `NOTIFYKIT_URL` | `http://localhost:8080` | NotifyKit API base URL |
| `NOTIFYKIT_SERVER_KEY` | — | The server key from step 2. **Required.** |
| `NOTIFYKIT_MANAGEMENT_KEY` | — | The management key from step 2. Without it, Admin calls return `KEY_NOT_CONFIGURED`. |
| `ADMIN_EMAILS` | *(empty)* | Comma-separated emails that get the Admin tab. If empty, **the first user who registers is the admin.** |
| `PORT` / `HOST` | `3000` / `127.0.0.1` | Where this app listens |
| `COOKIE_SECURE` | `false` | Set to `true` behind HTTPS |
| `DATA_FILE` | `data/db.json` | This app's own user store |

When it starts, the console prints which NotifyKit URL it uses and a short hint of each key (never the full key).

## 4. First run checklist

1. **Register.** Your account is stored here with an scrypt-hashed password, and the app calls `PUT /api/v1/users/{id}` to sync you to NotifyKit. Your `external_user_id` is a random `usr_…` id.
2. **Admin → Providers.** Enter your Brevo SMTP login, SMTP key and from-address, then **Save** and **Test**. The status should change from `UNVERIFIED` to `VERIFIED`. If you skip this step, every email delivery ends `FAILED` with `PROVIDER_NOT_CONFIGURED`, because NotifyKit has no fallback provider.
3. **Send** a notification to yourself on the EMAIL channel, then click **View delivery status**. Turn on auto-refresh to watch `PENDING` change to `ACCEPTED` or `FAILED`, with each attempt listed.
4. Open the **Inbox** and mark the notification as read.

## What each button calls

| Tab | Action | NotifyKit call | Key |
|---|---|---|---|
| Register | create account | `PUT /users/{id}` | server |
| Account | re-sync / delete account | `PUT /users/{id}` / `DELETE /users/{id}` | server |
| Send | send, with optional schedule, priority, type, channels, template, data and Idempotency-Key | `POST /notifications` | server |
| Status | notification, its deliveries, each delivery's attempts | `GET /notifications/{id}`, `GET /notifications/{id}/deliveries`, `GET /deliveries/{id}/attempts`, `GET /deliveries/{id}` | server |
| Status (admin) | all project notifications, paged by cursor | `GET /notifications?cursor=` | management |
| Inbox | list / mark read / mark all read | `GET /users/{id}/inbox`, `PATCH …/inbox/{nid}/read`, `POST …/inbox/read-all` | server |
| Preferences | view / save / opt in to marketing | `GET` / `PUT /users/{id}/preferences` | server |
| Devices | register / remove a push device | `POST /users/{id}/devices`, `DELETE /users/{id}/devices/{did}` | server |
| Admin → Project | project info, each key's scopes, health | `GET /project` (with both keys), `GET /healthz`, `GET /readyz` | both |
| Admin → Providers | list / save / test / delete | `GET /project/providers`, `PUT`/`POST …/test`/`DELETE /project/providers/{email\|push}` | management |
| Admin → Dead letters | list / detail / retry | `GET /admin/dlq`, `GET /admin/dlq/{id}`, `POST /admin/dlq/{id}/retry` | management |
| Admin → API keys | list / create / rotate / revoke | `GET`/`POST /project/api-keys`, `POST …/{kid}/rotate`, `DELETE …/{kid}` | management |
| Admin → Types | view / replace notification types | `GET`/`PUT /project/types` | management |

## Things to try (to see how NotifyKit behaves)

| Try this | Expected result |
|---|---|
| Send with an Idempotency-Key, then press **Send exactly the same request again** | `202` with the **same** `notification_id`, and the log shows `Idempotent-Replayed: true` |
| Reuse that key but change the title | `409 IDEMPOTENCY_KEY_REUSED` |
| Send with both channels unticked | `400 INVALID_REQUEST`, with `details: [{field: "channels", …}]` |
| Send with template `otp_email` | `202`. NotifyKit renders the OTP email from its database and the email arrives with the code |
| Same, but delete `otp` from the template variables | `400 INVALID_REQUEST` naming the missing variable; nothing is queued |
| Send `otp_email` with PUSH ticked | `400 INVALID_REQUEST`: the template has no push text |
| Send type `MARKETING` before opting in | `422 NO_ELIGIBLE_RECIPIENTS`: marketing is off until you opt in |
| Preferences → **Opt in to marketing**, then send `MARKETING` again | `202` |
| Untick a mandatory type (`OTP`, `SECURITY_ALERT`) and save | `400 INVALID_REQUEST`: "notification type cannot be disabled" |
| Send PUSH with no device registered | `422 NO_ELIGIBLE_RECIPIENTS` |
| Register a fake device, then send PUSH | `202`, then the attempt fails at FCM (`FCM_*`) or with `PROVIDER_NOT_CONFIGURED` |
| Schedule a notification for a few minutes from now | `202` with `scheduled_at`. It stays out of the inbox and gets no attempts until that time. |
| Send EMAIL with no email provider configured | the delivery ends `FAILED`, and the attempt shows `PROVIDER_NOT_CONFIGURED` |
| Save the email provider with a wrong SMTP key, then **Test** | `verification_status: FAILED` with an `SMTP_*` reason |
| Admin → API keys → revoke the management key itself | `409 CONFLICT`: a key can't revoke itself |
| Stop NotifyKit and press anything | the log shows `NOTIFYKIT_UNREACHABLE` from this app (HTTP 502) |

**Filling the dead-letter queue.** A delivery is dead-lettered only after a *transient* failure has used up its 5 attempts. Backoff between attempts grows from 10 s to 15 min, so this takes a while. Permanent failures such as `PROVIDER_NOT_CONFIGURED` go straight to `FAILED` and never enter the DLQ. To produce one, point the email provider at an SMTP server that answers with 4xx errors, or at one that is temporarily unavailable, then use **Retry** once it is back.

## Security notes

- **The NotifyKit keys never leave the backend.** The browser receives only a short hint (`nk_live_AbCd…wxyz`). Newly created or rotated key secrets appear once in the Admin panel and are redacted from the API log. Provider passwords and service-account JSON are also redacted from the log.
- **Passwords** are hashed with scrypt (N=16384, random 16-byte salt per user) and compared in constant time. Logins for unknown emails take the same time as real ones.
- **Sessions** use a random 256-bit token in an `HttpOnly; SameSite=Strict` cookie, with `Secure` when `COOKIE_SECURE=true`. State-changing requests must be JSON and same-origin.
- **Authorization inside this app:** NotifyKit trusts whatever `external_user_id` the backend sends, so the backend always uses the logged-in user's own id. Users can view status only for notifications they sent. Sending to other users or to `ALL_USERS`, and everything under Admin, requires an admin.
- A strict CSP is applied (no inline scripts), and all remote text is rendered with `textContent`.

## Limitations (it's a demo)

- Users are stored in a JSON file (`data/db.json`), and sessions are kept in memory, so restarting the app logs everyone out. Use a real database and session store in production.
- NotifyKit has no "list devices" route, so this app remembers the device ids it registered. Devices registered elsewhere won't appear here.
- Rotating or revoking the key this app uses breaks it until you put the new secret in `.env` and restart. The Keys table labels the keys this app uses.

## Troubleshooting

| You see | Cause |
|---|---|
| `NOTIFYKIT_UNREACHABLE` | NotifyKit isn't running at `NOTIFYKIT_URL` |
| `KEY_NOT_CONFIGURED` | `NOTIFYKIT_SERVER_KEY` or `NOTIFYKIT_MANAGEMENT_KEY` is empty in `.env` |
| `401 UNAUTHENTICATED` from NotifyKit | the key is wrong, revoked or expired, the project is suspended, or NotifyKit's `NOTIFYKIT_API_KEY_PEPPER` changed (which invalidates every key) |
| `503 SERVICE_UNAVAILABLE` on providers | `NOTIFYKIT_ENCRYPTION_KEYS` is not set on NotifyKit |
| `404` from `/platform/projects` | `NOTIFYKIT_PLATFORM_TOKEN` is not set on NotifyKit |
| Deliveries stay `PENDING` | no worker is running: use `NOTIFYKIT_ROLE=all` or start a worker, and check Redis |
| `node: bad option: --env-file` | Node is older than 20.6 |
