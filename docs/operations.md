# Operations

## Health

| Endpoint | Meaning | Use |
|---|---|---|
| `GET /healthz` | Process is running | Liveness — does not fail when a dependency is down |
| `GET /readyz` | PostgreSQL (all roles) + Redis (worker roles) reachable | Readiness — 503 with `{"postgres":"ok","redis":"unavailable"}` |

## Logs

Structured `slog` (`NOTIFICATION_LOG_FORMAT=json` in production). Correlation fields:
`request_id`, `project_id`, `key_id`, `notification_id`, `delivery_id`, `retry_cycle`,
`attempt`, `cycle_attempt`, `provider_type`, `provider_config_version`, `decision`,
`error_code`. Secrets, auth headers, bodies and full recipients are never logged.

Useful events: `http.request`, `send.stored`, `send.no_recipients`, `outbox.event_processed`,
`outbox.event_retry_scheduled`, `outbox.event_dead`, `delivery.accepted`,
`delivery.retry_scheduled`, `delivery.failed_permanently`, `delivery.outcome_unknown`,
`delivery.dead_lettered`, `retry_scheduler.republished`, `provider.credentials_unavailable`,
`dlq_retry.requested`, `audit.record_failed`.

## Metrics

A Prometheus endpoint is **planned**. Until then, derive metrics from logs or SQL:

```sql
-- outbox lag (alert if > 1 min)
SELECT NOW() - MIN(next_retry_at) FROM notification_outbox_events
WHERE status = 'PENDING' AND next_retry_at <= NOW();

-- outbox events that gave up (alert if > 0)
SELECT project_id, event_type, last_error, updated_at FROM notification_outbox_events WHERE status = 'FAILED';

-- deliveries by project/status, last hour
SELECT project_id, channel, status, COUNT(*) FROM notification_deliveries
WHERE created_at > NOW() - INTERVAL '1 hour' GROUP BY 1, 2, 3 ORDER BY 1, 2, 3;

-- DLQ size and age per project
SELECT project_id, COUNT(*), MIN(dead_lettered_at) FROM notification_deliveries
WHERE dead_lettered_at IS NOT NULL GROUP BY 1;

-- ambiguous outcomes needing reconciliation
SELECT project_id, COUNT(*) FROM notification_deliveries WHERE status = 'UNKNOWN' GROUP BY 1;

-- provider errors by code, last hour
SELECT d.project_id, a.provider_type, a.error_code, COUNT(*)
FROM notification_delivery_attempts a JOIN notification_deliveries d ON d.id = a.delivery_id
WHERE a.status = 'FAILED' AND a.attempted_at > NOW() - INTERVAL '1 hour' GROUP BY 1, 2, 3;
```

Also alert on: rising `401` rates (`http.request status=401`), `429` per project,
`provider.credentials_unavailable`, readiness failures.

## Runbooks

**A project's emails stopped.**
1. `GET /api/v1/project/providers` (management key): `enabled`, `verification_status`, `version`.
2. `POST /api/v1/project/providers/email/test`.
3. `GET /api/v1/deliveries/{id}/attempts` → `error_code` (`PROVIDER_NOT_CONFIGURED`,
   `PROVIDER_DISABLED`, `SMTP_PERMANENT`, `SMTP_TEMPORARY`, …).
4. Fix credentials with `PUT …/providers/email`; transient failures retry automatically,
   dead-lettered ones need a manual retry.

**Dead-letter queue is growing.** Inspect `GET /api/v1/admin/dlq` and `/admin/dlq/{id}`;
after fixing the cause, `POST /admin/dlq/{id}/retry` (new cycle, full attempt budget). Retries
are audited with the calling key.

**`UNKNOWN` deliveries.** The provider may have accepted the message (timeout mid-send).
Check the provider's logs/dashboard for the recipient and time before retrying; NotifyKit
deliberately does not resend these.

**Outbox events `FAILED`.** They exhausted 10 publish attempts (Redis down for a long time).
After Redis is healthy: `UPDATE notification_outbox_events SET status='PENDING', attempts=0,
next_retry_at=NOW() WHERE status='FAILED' AND id = '…';` — publishing is idempotent.

**Worker crashed mid-send.** Nothing to do: the lease (5 min) expires and lease recovery
republishes; the abandoned attempt is marked `LEASE_EXPIRED`. A duplicate email is possible if
the provider had already accepted it (at-least-once).

**Encryption key rotation.** See [security.md](security.md#provider-credentials).

**Compromised API key.** `DELETE /api/v1/project/api-keys/{kid}` (management key) or, if the
management key is compromised, suspend the project via the platform API, mint a new
management key with `POST /api/v1/platform/projects/{pid}/api-keys`, revoke the old keys and
reactivate.

## Retention

| Data | Default | Action |
|---|---|---|
| `idempotency_keys` | 24 h | Deleted automatically by workers |
| `notification_outbox_events` (`PROCESSED`) | kept | Schedule cleanup, e.g. 30 days |
| notifications / deliveries / attempts / inbox | kept | Define per your policy; deleting a notification cascades |
| `audit_logs` | kept | Keep per compliance requirements |

```sql
DELETE FROM notification_outbox_events WHERE status = 'PROCESSED' AND processed_at < NOW() - INTERVAL '30 days';
DELETE FROM notifications n WHERE created_at < NOW() - INTERVAL '180 days'
  AND NOT EXISTS (SELECT 1 FROM notification_deliveries d
                  WHERE d.project_id = n.project_id AND d.notification_id = n.id
                    AND d.status IN ('PENDING','PROCESSING','RETRYING'));
```

## Delivery guarantee

At-least-once processing. Idempotency keys stop duplicate *acceptance*; deterministic task
IDs, claim tokens and leases stop duplicate *processing*; but a provider can accept a message
just before a worker crashes, so exactly-once email/push is not guaranteed.


Update all workers together: old workers don't recognise DELIVERY_RETRY_DUE and will fail those events until a new worker picks them up.
Long Redis outages: after 10 failed publishes (about an hour), the event becomes FAILED and the delivery stays PENDING. Previously the scheduler kept trying forever. The reset steps in operations.md also work for these events.
Existing issue, not changed: crash recovery can loop without pausing while an expired delivery waits in the queue. It's a small fix if you want it.