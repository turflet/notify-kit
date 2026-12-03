# Architecture

NotifyKit is **one logical service** with its **own central PostgreSQL** and **Redis**.
Many API and worker replicas serve all projects. Client applications integrate
only through the REST API.

```text
                   Client backends (any language)
                   Authorization: Bearer nk_live_<project key>
                                  │  HTTPS + JSON
                                  ▼
┌──────────────────────── NotifyKit API (role=api, N replicas) ────────────────────────┐
│ request id → auth (HMAC key lookup) → immutable ProjectContext → scope → rate limit  │
│ → validate → ONE transaction: notification + deliveries + inbox rows + outbox event │
│   (+ idempotency record)                                       → 202 Accepted       │
└───────────────────────────────────────┬──────────────────────────────────────────────┘
                                        ▼
                         Central PostgreSQL (NotifyKit-owned)
     projects · project_api_keys · project_provider_configs (encrypted) · audit_logs
     project_users · notifications · notification_deliveries · attempts · outbox
     user_notifications · notification_preferences · user_devices · idempotency_keys
                                        │
┌──────────────────────── NotifyKit workers (role=worker, N replicas) ─────────────────┐
│ Outbox worker   claims events (FOR UPDATE SKIP LOCKED + lease) → enqueue tasks       │
│ Retry scheduler due RETRYING / lease-expired PROCESSING → re-enqueue                 │
│ Asynq workers   task {project_id, delivery_id, retry_cycle}                          │
│                 → load (project_id, delivery_id) → claim with token                  │
│                 → resolve THAT project's provider (decrypt on demand, cached)        │
│                 → attempt (records provider config id/version) → send → classify    │
└───────────────────────────────────────┬──────────────────────────────────────────────┘
                                        ▼
                     Brevo SMTP / Firebase FCM — with the project's own credentials
```

## Components

| Component | Code | Responsibility |
|---|---|---|
| REST API | `internal/httpapi` | Auth, scopes, validation, envelopes, rate limit, routing |
| Use cases | `internal/app` | Send, query, users/inbox/preferences/devices, DLQ, keys, providers, types, projects |
| Repositories | `internal/postgres` | Tenant-scoped SQL; claims, leases, outbox |
| Vault | `internal/vault` | AES-256-GCM, versioned keys, AAD = project + channel |
| Providers | `internal/provider` (+ `brevo`, `fcm`) | Validate settings, build adapters, per-project resolver |
| Queue | `internal/queue` | Asynq publisher/handler, namespaced queues, deterministic task IDs |
| Workers | `internal/worker` | Outbox worker, pollers |
| Composition root | `service.go`, `cmd/notifykit` | Wiring, process roles, migrations |

## Lifecycle of one notification

1. **Accept.** `POST /api/v1/notifications`. The key's project is the tenant. Recipient
   snapshots are upserted into `project_users`. Eligible recipients are resolved inside
   the project (preferences, consent, email present / active device). One transaction
   writes the notification, one delivery per (recipient, channel) — one per device for
   push — inbox rows, a `NOTIFICATION_CREATED` outbox event and the idempotency record.
   Response: `202` with delivery IDs.
2. **Publish.** The outbox worker claims due events (scheduled notifications become due at
   `scheduled_at`) and enqueues one task per `PENDING` delivery. Task ID =
   `<prefix>:<project>:delivery:<id>:cycle:<n>:v:<updated_at µs>`, so republishing the same
   state is deduplicated by Asynq.
3. **Deliver.** A worker loads the delivery by `(project_id, delivery_id)`, rejects tasks
   from an older retry cycle, claims it with a token, resolves the project's provider,
   records a `PROCESSING` attempt, sends under a heartbeat that renews the lease.
4. **Classify.**

   | Provider outcome | Delivery becomes |
   |---|---|
   | accepted | `ACCEPTED` (provider accepted — not proof of inbox delivery) |
   | `TRANSIENT` (4xx SMTP, throttling, FCM unavailable, credentials not decryptable) | `RETRYING` with exponential backoff + jitter, honouring `Retry-After`; after `MaxAttemptsPerCycle` → `FAILED` + dead-lettered |
   | `PERMANENT` (5xx SMTP, invalid token, provider not configured/disabled) | `FAILED` (FCM `UNREGISTERED` also deactivates the device) |
   | `AMBIGUOUS` (timeout after the request was written) | `UNKNOWN` — never resent automatically |

5. **Retry.** The retry scheduler moves due `RETRYING` deliveries to `PENDING` and writes a
   `DELIVERY_RETRY_DUE` outbox event for each, in one transaction; the outbox worker then
   publishes them (same retry cycle). Lease recovery republishes `PROCESSING` deliveries
   whose lease expired (worker crash). Asynq's own retries only cover handler
   crashes / infrastructure errors.
6. **Manual retry.** `POST /api/v1/admin/dlq/{id}/retry` moves a dead-lettered delivery to
   a new retry cycle with a full attempt budget via a `DELIVERY_RETRY_REQUESTED` outbox event.

`DELIVERED` exists in the schema but **is not produced**: provider webhooks are planned.

## Tenant isolation

* The tenant is **only** derived from the API key: `ProjectContext{ProjectID, ProjectSlug,
  KeyID, Scopes}` is created by the auth middleware and passed explicitly to every use case.
* Request bodies are decoded strictly: unknown fields — including `project_id` — are rejected.
* Every tenant-owned table has `project_id NOT NULL`. Parents expose `UNIQUE (project_id, id)`
  and children reference them with **composite foreign keys**, so a delivery can't point at
  another project's notification, an attempt at another project's delivery, an inbox row at
  another project's notification.
* Every repository method takes `projectID` and filters by `(project_id, id)`. A foreign
  resource returns the same `404` as a missing one.
* Platform-wide workers (outbox claim, retry scan) read across projects but carry each row's
  `project_id` into every subsequent call; outbox payloads must match the event row's project.
* Queue tasks carry `project_id`; the worker loads the delivery by `(project_id, id)`.
* Provider credentials are encrypted with AAD = `project_id|channel`; a ciphertext copied into
  another project fails to decrypt. There is no global or cross-project fallback provider.
* Same `external_user_id` in two projects = two unrelated users.

## Data model

| Table | Key | Notes |
|---|---|---|
| `projects` | `id`, unique `slug` | `ACTIVE` / `SUSPENDED` |
| `project_api_keys` | `id`, unique `key_hash` | HMAC only; scopes, env, expiry, revocation, rotation link |
| `project_notification_types` | `(project_id, type)` | category `SECURITY`/`TRANSACTIONAL`/`MARKETING`, mandatory |
| `project_provider_configs` | unique `(project_id, channel)` | encrypted credentials, key version, config version, verification |
| `audit_logs` | `id` | key, provider, type, project changes |
| `project_users` | `(project_id, external_user_id)` | email, name, locale, metadata ≤ 8 KiB |
| `notifications` | `id`, unique `(project_id, id)` | |
| `notification_deliveries` | `id`, FK `(project_id, notification_id)` | lease token, retry cycle, DLQ |
| `notification_delivery_attempts` | FK `(project_id, delivery_id)` | provider type/config id/version, error code |
| `notification_outbox_events` | `id`, `project_id` | lease token |
| `user_notifications` | `(project_id, user_id, notification_id)` | inbox |
| `notification_preferences` | `(project_id, user_id, type)` | missing row = category default |
| `user_devices` | unique `(project_id, fcm_token)` | |
| `idempotency_keys` | `(project_id, idempotency_key)` | 24 h TTL, cleaned by workers |

Migrations: `migrations/000001_create_platform.*.sql`, `000002_create_tenant_notification_tables.*.sql`,
`000003_create_notification_templates.*.sql` (shared template catalogue, no tenant data).
