# API reference

Base path `/api/v1`. JSON only. The machine-readable contract is
[`api/openapi.yaml`](../api/openapi.yaml); a test checks that it lists exactly the routes
the server registers.

## Authentication

| Credential | Header | Used for |
|---|---|---|
| Project API key | `Authorization: Bearer nk_live_…` / `nk_test_…` | Everything under `/api/v1` except `/platform` |
| Platform token | `Authorization: Bearer <NOTIFYKIT_PLATFORM_TOKEN>` | `/api/v1/platform/*` only (operator) |

A project key identifies **one project**. `external_user_id` in a path identifies a user
*inside* that project; your backend must authenticate its own user before calling.

### Scopes

| Scope | Grants |
|---|---|
| `notifications:send` | `POST /notifications` |
| `notifications:read` | list/get notifications, deliveries, attempts |
| `users:write` | `PUT/DELETE /users/{id}` |
| `inbox:read` / `inbox:write` | read inbox / mark read |
| `preferences:read` / `preferences:write` | user preferences |
| `devices:write` | register/remove devices |
| `providers:manage` | provider configuration and tests |
| `keys:manage` | create/list/revoke/rotate keys (may grant any data scope; management scopes only if held) |
| `dlq:manage` | dead-letter list/detail/retry |
| `types:manage` | notification types |

A new project gets a **server key** (all data scopes) and a **management key**
(`providers:manage keys:manage dlq:manage types:manage notifications:read`).

## Envelope

```json
{ "success": true,  "data": { … }, "error": null }
{ "success": false, "data": null,  "error": { "code": "INVALID_REQUEST", "message": "…",
  "details": [{ "field": "channels", "reason": "At least one channel is required." }],
  "request_id": "8f97fc72bcb6…" } }
```

Every response carries `X-Request-ID` (your valid `X-Request-ID` header is reused).

| Status | Code | When |
|---|---|---|
| 400 | `INVALID_REQUEST` | Validation, malformed JSON, **unknown field (e.g. `project_id`)**, bad cursor, unknown type |
| 401 | `UNAUTHENTICATED` | Missing, malformed, unknown, revoked or expired key; suspended project |
| 403 | `FORBIDDEN` | Missing scope; granting a management scope you lack |
| 404 | `NOT_FOUND` | Missing **or another project's** resource; unknown route |
| 409 | `IDEMPOTENCY_KEY_REUSED` | Same Idempotency-Key, different request |
| 409 | `CONFLICT` | Slug taken; a key revoking itself |
| 413 | `PAYLOAD_TOO_LARGE` | Body > 1 MiB (send/users) or > 64 KiB (management) |
| 422 | `NO_ELIGIBLE_RECIPIENTS` | Nobody eligible (no email/device, preferences, marketing consent) |
| 429 | `RATE_LIMITED` | Per-project token bucket empty; `Retry-After` header |
| 500 | `INTERNAL` | Unexpected; details only in server logs |
| 503 | `SERVICE_UNAVAILABLE` | Encryption keys not configured; `/readyz` dependency down |

## Send

`POST /api/v1/notifications` — scope `notifications:send`

```json
{
  "type": "ORDER_CREATED",
  "title": "Order confirmed",
  "body": "Your order ORD-100 is confirmed.",
  "html_body": "<p>Your order <strong>ORD-100</strong> is confirmed.</p>",
  "priority": "NORMAL",
  "channels": ["EMAIL", "PUSH"],
  "recipients": [{ "external_user_id": "user_123", "email": "user@example.com", "name": "A User" }],
  "data": { "order_id": "ORD-100" },
  "scheduled_at": null
}
```

* Either `recipients` (≤ 1000 snapshots; upserted into the project's users — omitted fields
  keep stored values) **or** `target`: `{"type":"ALL_USERS"}` / `{"type":"SELECTED_USERS","user_ids":[…]}`.
  `SEGMENT` returns 400 (not implemented).
* `title` = email subject and push title; `html_body` is required for `EMAIL`; `title` and
  `body` for `PUSH`. Limits: `html_body` 256 KiB, `body` 16 KiB, `data` 16 KiB.
* `template` + `template_vars` (16 KiB) render a stored template into the content fields you
  leave empty; explicit fields win. An unknown template, a missing or `null` variable, or a
  channel the template has no content for returns 400 and nothing is queued. Send codes as
  strings (`"012345"`) to keep leading zeros. Available templates:

  | Template | Channels | Variables |
  |---|---|---|
  | `otp_email` | `EMAIL` | `app_name`, `otp`, `expires_minutes` |

  ```json
  { "type": "OTP", "priority": "HIGH", "channels": ["EMAIL"], "template": "otp_email",
    "template_vars": { "app_name": "Acme", "otp": "482913", "expires_minutes": 5 },
    "recipients": [{ "external_user_id": "user_123", "email": "user@example.com" }] }
  ```
* `priority`: `HIGH` → critical queue, `NORMAL` (default), `LOW`.
* `scheduled_at` (UTC): nothing is published, and nothing appears in the inbox, before then.

`202 Accepted` — the notification is durably stored; delivery is asynchronous.

```json
{ "success": true, "error": null, "data": {
  "notification_id": "24641609-…", "status": "ACCEPTED", "scheduled_at": null,
  "recipient_count": 1, "email_deliveries": 1, "push_deliveries": 1,
  "deliveries": [
    { "delivery_id": "7b7c…", "external_user_id": "user_123", "channel": "EMAIL", "status": "PENDING" },
    { "delivery_id": "91aa…", "external_user_id": "user_123", "channel": "PUSH",  "status": "PENDING" }
  ],
  "deliveries_truncated": false } }
```

### Idempotency

Send `Idempotency-Key: <1-255 printable ASCII>` (e.g. `order-created-ORD-100`).

* Same key + same request (compared after JSON canonicalisation, so formatting doesn't
  matter) → the original `202` body, header `Idempotent-Replayed: true`.
* Same key + different request → `409 IDEMPOTENCY_KEY_REUSED`.
* Concurrent duplicates wait on a PostgreSQL unique key; exactly one notification is created.
* Keys are per project and kept 24 h.

This prevents duplicate *acceptance*. It does not make provider delivery exactly-once.

## Status and history (scope `notifications:read`)

| Route | Returns |
|---|---|
| `GET /notifications?limit=20&cursor=…` | `{items:[notification], next_cursor}` newest first |
| `GET /notifications/{id}` | notification incl. `html_body` |
| `GET /notifications/{id}/deliveries` | `{items:[delivery]}` |
| `GET /deliveries/{id}` | delivery: `status`, masked `recipient`, `attempt_count`, `retry_cycle`, `next_retry_at`, `sent_at`, `dead_lettered_at`, `provider_message_id`, `failure_reason` |
| `GET /deliveries/{id}/attempts` | `{items:[{attempt_number, retry_cycle, status, provider_type, provider_config_version, error_code, error_message, attempted_at}]}` |

Delivery statuses: `PENDING`, `PROCESSING`, `RETRYING`, `ACCEPTED`, `FAILED`, `UNKNOWN`,
`CANCELLED`. (`DELIVERED` is reserved for provider webhooks — planned.)

Pagination: keyset cursors, `limit` 1–100 (default 20), stable order `(created_at, id)`.
DLQ and platform lists use `limit`/`offset`.

## Users, inbox, preferences, devices

| Route | Scope | Notes |
|---|---|---|
| `PUT /users/{uid}` | `users:write` | `{email?, name?, locale?, metadata?}`; omitted/null = keep, `""` = clear |
| `DELETE /users/{uid}` | `users:write` | Deletes recipient, inbox, preferences, devices; deliveries keep audit rows with recipient `[deleted]`; pending ones `CANCELLED` |
| `GET /users/{uid}/inbox?limit&cursor` | `inbox:read` | `{items, unread_count, next_cursor}` |
| `PATCH /users/{uid}/inbox/{nid}/read` | `inbox:write` | Idempotent |
| `POST /users/{uid}/inbox/read-all` | `inbox:write` | `{updated_count}` |
| `GET /users/{uid}/preferences` | `preferences:read` | Every project type with effective flags |
| `PUT /users/{uid}/preferences` | `preferences:write` | `{"preferences":[{"type","email_enabled","push_enabled"}]}` |
| `POST /users/{uid}/devices` | `devices:write` | `{"fcm_token","platform": ANDROID\|IOS\|WEB}` → 201 |
| `DELETE /users/{uid}/devices/{did}` | `devices:write` | Deactivates |

Consent: a missing preference row means **ON** for `SECURITY`/`TRANSACTIONAL` types and
**OFF** for `MARKETING` types (explicit opt-in). Mandatory types always deliver and can't be
switched off (400).

## Management

| Route | Scope |
|---|---|
| `GET /project` | any key — project + calling key's scopes |
| `GET` / `PUT /project/types` | `types:manage` — `{"types":[{"type","category","mandatory"}]}` |
| `GET /project/providers` | `providers:manage` |
| `PUT /project/providers/{email\|push}` | `providers:manage` — see [providers.md](providers.md) |
| `POST /project/providers/{email\|push}/test` | `providers:manage` |
| `DELETE /project/providers/{email\|push}` | `providers:manage` |
| `POST /project/api-keys` | `keys:manage` — `{name, scopes, environment, expires_at}` → 201 with `secret` (once) |
| `GET /project/api-keys` | `keys:manage` — metadata only |
| `DELETE /project/api-keys/{kid}` | `keys:manage` — 409 for the calling key itself |
| `POST /project/api-keys/{kid}/rotate` | `keys:manage` — `{overlap_seconds}` (default 86400, max 604800) |
| `GET /admin/dlq?limit&offset` | `dlq:manage` |
| `GET /admin/dlq/{id}` | `dlq:manage` — delivery + attempts |
| `POST /admin/dlq/{id}/retry` | `dlq:manage` — 202, new retry cycle |

## Platform (operator)

| Route | |
|---|---|
| `POST /platform/projects` | `{slug, name, environment}` → project + `management_key` + `server_key` (secrets once) |
| `GET /platform/projects` | list |
| `GET /platform/projects/{pid}` | get |
| `PATCH /platform/projects/{pid}` | `{"status":"SUSPENDED"\|"ACTIVE"}` |
| `POST /platform/projects/{pid}/api-keys` | create any key (recovery) |

The platform API returns 404 when `NOTIFYKIT_PLATFORM_TOKEN` is not set.

## Health

`GET /healthz` — process liveness, no dependency checks.
`GET /readyz` — PostgreSQL (all roles) and Redis (worker roles); reports `ok`/`unavailable`
per dependency, never connection details.
