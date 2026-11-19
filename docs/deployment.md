# Deployment

One image (`deployments/Dockerfile`), one binary, several roles.

```text
notifykit migrate            one-off step per release (before new pods start)
notifykit serve              NOTIFYKIT_ROLE=api     → REST API (scale for traffic)
notifykit serve              NOTIFYKIT_ROLE=worker  → outbox, retry scheduler, delivery workers
notifykit serve              NOTIFYKIT_ROLE=all     → both (local development only)
notifykit reencrypt          after adding a new encryption key
notifykit gen-key            prints a random base64 32-byte key
```

Run API and workers as separate deployments so email latency never blocks API traffic.
Both are stateless; scale horizontally. Every role serves `/healthz` and `/readyz`.

## Configuration

| Variable | Default | Notes |
|---|---|---|
| `DATABASE_URL` | — | NotifyKit's **own** PostgreSQL (or `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME`, `DB_SSLMODE` — default `require`) |
| `NOTIFYKIT_DB_MAX_CONNS` | 25 | Per process |
| `REDIS_ADDR` / `REDIS_USERNAME` / `REDIS_PASSWORD` / `REDIS_DB` / `REDIS_TLS` | `localhost:6379` | |
| `NOTIFYKIT_ROLE` | `all` | `api` · `worker` · `all` |
| `NOTIFYKIT_HTTP_ADDR` | `:8080` | |
| `NOTIFYKIT_API_KEY_PEPPER` | — **required**, ≥ 32 bytes | Secret. Changing it invalidates all keys |
| `NOTIFYKIT_ENCRYPTION_KEYS` | — | `1:<base64 32B>[,2:<base64 32B>]`. Without it, provider management returns 503 |
| `NOTIFYKIT_ENCRYPTION_ACTIVE_KEY` | 1 | Version used for new ciphertexts |
| `NOTIFYKIT_PLATFORM_TOKEN` | empty (platform API off) | ≥ 32 chars; operator only |
| `NOTIFYKIT_RATE_LIMIT_RPS` / `_BURST` | 50 / 100 | Per project, per API replica |
| `NOTIFYKIT_QUEUE_PREFIX` | `notifykit` | Queues `<prefix>:notification:{critical,default,low}` (weights 6/3/1) |
| `NOTIFYKIT_WORKER_CONCURRENCY` | 10 | Asynq concurrency per worker |
| `NOTIFYKIT_ASYNQ_MAX_RETRY` | 3 | Crash/infra retries only |
| `NOTIFICATION_LOG_LEVEL` / `_FORMAT` / `_FILE` | `info` / auto / — | Use `json` in production |

Delivery defaults (in code, `app.DeliveryPolicy`): 5 attempts per cycle, email timeout 30 s,
push 20 s, heartbeat 1 min, backoff 10 s → 15 min with full jitter, leases 5 min.

## Secrets

Inject `NOTIFYKIT_API_KEY_PEPPER`, `NOTIFYKIT_ENCRYPTION_KEYS`, `NOTIFYKIT_PLATFORM_TOKEN`,
database and Redis passwords from your secret manager (Kubernetes Secrets, AWS Secrets
Manager, Vault…). Never bake them into images or commit `.env`.

## Migrations

* Run `notifykit migrate` **once per release** as a job before rolling out new pods. A
  PostgreSQL advisory lock makes accidental concurrent runs safe; applied migrations are
  checksummed and an edited migration is refused.
* Version table: `notifykit_schema_migrations`.
* The v2 schema refuses to install into a database that has v1 (per-project) notification tables.
* `migrate-down` drops tables and data — development only, never part of a production deploy.
* Test upgrades against a copy of production first.

## Networking

```text
Internet ─TLS─▶ ingress / load balancer ─▶ api pods :8080
                                           worker pods (no ingress)
                     private network ─▶ PostgreSQL, Redis (never public)
```

* Publish only the API through TLS ingress. Workers need no inbound traffic except probes.
* Probes: liveness `GET /healthz`, readiness `GET /readyz`.
* Graceful shutdown: on SIGTERM the API stops accepting, workers stop polling and drain
  in-flight tasks (30 s budget). Interrupted outbox events/deliveries are reclaimed after
  their lease.

## Kubernetes sketch

```yaml
apiVersion: batch/v1
kind: Job
metadata: { name: notifykit-migrate }
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migrate
          image: registry.example.com/notifykit:2.0.0
          args: ["migrate"]
          envFrom: [{ secretRef: { name: notifykit } }]
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: notifykit-api }
spec:
  replicas: 3
  selector: { matchLabels: { app: notifykit-api } }
  template:
    metadata: { labels: { app: notifykit-api } }
    spec:
      containers:
        - name: api
          image: registry.example.com/notifykit:2.0.0
          env: [{ name: NOTIFYKIT_ROLE, value: api }]
          envFrom: [{ secretRef: { name: notifykit } }]
          ports: [{ containerPort: 8080 }]
          livenessProbe: { httpGet: { path: /healthz, port: 8080 } }
          readinessProbe: { httpGet: { path: /readyz, port: 8080 } }
# notifykit-worker: same, NOTIFYKIT_ROLE=worker, no Service/Ingress.
```

## Scaling notes

* API: CPU-light; scale on request rate. The rate limiter is per replica, so the effective
  per-project limit is `replicas × RPS`.
* Workers: scale on queue depth. Each worker uses `NOTIFYKIT_WORKER_CONCURRENCY` DB
  connections at most for deliveries; size `NOTIFYKIT_DB_MAX_CONNS` accordingly.
* `ALL_USERS` sends to very large projects build all deliveries in one request/transaction
  (batched inserts of 500). Paginated fan-out for bulk campaigns is planned.
