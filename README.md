# NotifyKit

**A central, multi-tenant notification microservice in Go.** Applications in any
language (Node.js, Python, Java, PHP, Go, …) send email and push notifications
through one HTTPS + JSON API. Each application is a **project** with its own API
keys, its own provider credentials (Brevo, Firebase…), its own users, inbox,
preferences and delivery history — strictly isolated from every other project.

```text
Node.js backend ─┐
Python backend ──┼── HTTPS + JSON ──▶ NotifyKit API ──▶ central PostgreSQL
Java backend ────┘   (API key)              │            (projects, keys, encrypted
                                            ▼             credentials, notifications)
                                   outbox → Redis/Asynq → workers ──▶ Brevo SMTP / FCM
                                                                      (per-project credentials)
```

Clients never import Go code, never touch NotifyKit's database or Redis, and
never send provider credentials with a request.

## Status

| Area | State |
|---|---|
| Projects, hashed API keys, scopes, rotation, revocation | Implemented, tested |
| Tenant isolation (`project_id` on every row, composite FKs, scoped queries) | Implemented, cross-tenant tests |
| Recipients by `external_user_id` (snapshots or sync), no client DB access | Implemented |
| Encrypted per-project provider credentials (AES-256-GCM, key versions, re-encrypt) | Implemented |
| Brevo SMTP (STARTTLS) | Implemented (adapter + verify) |
| Firebase Cloud Messaging HTTP v1 | Implemented, tested against a fake FCM server; **not yet run against real Firebase** |
| Transactional outbox, Asynq workers, leases, retries, DLQ, manual retry | Implemented, tested |
| Idempotency-Key on send (incl. concurrent duplicates) | Implemented, tested |
| Per-project rate limiting | Implemented **per replica** (in-memory) |
| Templates, segments, webhooks / `DELIVERED`, quotas, metrics endpoint, dashboard, SDKs | **Planned — not implemented** |

## Run locally

```sh
cp deployments/.env.example .env      # then fill in the secrets (see below)
docker compose -f deployments/docker-compose.yml --env-file .env up --build
```

Generate secrets with the binary itself:

```sh
go run ./cmd/notifykit gen-key   # use for NOTIFYKIT_API_KEY_PEPPER and NOTIFYKIT_ENCRYPTION_KEY_1
openssl rand -hex 32             # NOTIFYKIT_PLATFORM_TOKEN
```

## First API call

```sh
# Operator: register a project → returns a management key and a server key (shown once)
curl -X POST http://localhost:8080/api/v1/platform/projects \
  -H "Authorization: Bearer $NOTIFYKIT_PLATFORM_TOKEN" \
  -d '{"slug":"turf-app","name":"Turf Booking"}'

# Project admin: configure the project's own Brevo account (management key)
curl -X PUT http://localhost:8080/api/v1/project/providers/email \
  -H "Authorization: Bearer $MANAGEMENT_KEY" \
  -d '{"provider":"BREVO_SMTP","settings":{"username":"login","from_email":"no-reply@turf.example.com"},
       "credentials":{"password":"brevo-smtp-key"}}'

# Backend: send (server key). 202 = durably accepted, not yet delivered.
curl -X POST http://localhost:8080/api/v1/notifications \
  -H "Authorization: Bearer $SERVER_KEY" -H "Idempotency-Key: order-created-100" \
  -d '{"type":"ORDER_CREATED","title":"Order confirmed","body":"Your order ORD-100 is confirmed.",
       "html_body":"<p>Your order <b>ORD-100</b> is confirmed.</p>","channels":["EMAIL"],
       "recipients":[{"external_user_id":"user_123","email":"user@example.com","name":"A User"}]}'
```

Client examples: [`examples/node`](examples/node/notifykit.mjs), [`examples/python`](examples/python/notifykit_client.py),
[`examples/java`](examples/java/NotifyKitExample.java), [`examples/curl.sh`](examples/curl.sh).

## Documentation

| Document | Content |
|---|---|
| [docs/index.html](docs/index.html) | All documentation as one browsable page |
| [docs/architecture.md](docs/architecture.md) | Components, request flow, tenant isolation |
| [docs/api.md](docs/api.md) · [api/openapi.yaml](api/openapi.yaml) | Routes, DTOs, errors, pagination, idempotency |
| [docs/security.md](docs/security.md) | API keys, scopes, encryption, privacy |
| [docs/providers.md](docs/providers.md) | Per-project Brevo / FCM configuration and rotation |
| [docs/deploy-home-laptop.md](docs/deploy-home-laptop.md) | Self-host on a laptop via Cloudflare Tunnel + connect Turflet |
| [docs/deployment.md](docs/deployment.md) | Docker, configuration, secrets, migrations, scaling |
| [docs/operations.md](docs/operations.md) | Health, logs, retry/DLQ recovery, runbooks |
| [docs/migration-from-current-notifykit.md](docs/migration-from-current-notifykit.md) | From the v1 library / per-project service |

## Develop

```sh
go test ./...                                    # unit tests
NOTIFYKIT_TEST_DSN="postgres://postgres:postgres@localhost:5432/notifykit_test?sslmode=disable" \
  go test -race ./...                            # + integration & cross-tenant tests
```
