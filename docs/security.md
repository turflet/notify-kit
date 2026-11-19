# Security and privacy

## Identities

| Identity | Who holds it | Can |
|---|---|---|
| Platform token (`NOTIFYKIT_PLATFORM_TOKEN`) | NotifyKit operator only | Create/suspend projects, mint keys for any project |
| Management key (`nk_live_…`, management scopes) | Project admin / CI | Providers, keys, types, DLQ — for its own project only |
| Server key (`nk_live_…`, data scopes) | Project backend | Send, read status, users/inbox/preferences/devices |
| `external_user_id` | Not a credential | Names a user inside the authenticated project |

Never put a project key in a browser, mobile app or public repository. Mobile/web
clients talk to **your** backend, which authenticates the end user and then calls NotifyKit.

## API keys

* Format `nk_<live|test>_<43 chars base64url>` — 256 bits of entropy. The prefix is not secret.
* Stored as `HMAC-SHA256(NOTIFYKIT_API_KEY_PEPPER, key)` with the prefix and last 4 characters
  for display. A database leak alone does not allow offline guessing (the pepper lives outside
  the database). Changing the pepper invalidates every key.
* The raw key is returned exactly once (create, rotate, project creation) and never logged.
* Authentication failures are uniform `401` (missing, malformed, unknown, revoked, expired,
  suspended project).
* `last_used_at` is updated at most once per minute per key.
* **Rotation** creates a replacement with the same name, scopes and environment and schedules
  the old key's `revoked_at` after an overlap (default 24 h, max 7 days, `0` = immediately).
* **Escalation guard:** `keys:manage` may grant data-plane scopes; it can grant a management
  scope only if the calling key holds it. A key can't revoke itself.
* Key create/revoke/rotate are written to `audit_logs`.

## Provider credentials

* Encrypted with **AES-256-GCM**, random 96-bit nonce per write, keys from
  `NOTIFYKIT_ENCRYPTION_KEYS` (`version:base64`, comma-separated) — outside PostgreSQL and
  source control. `encryption_key_version` is stored per row.
* Additional authenticated data = `notifykit/provider-credentials/v1|<project_id>|<channel>`:
  ciphertext copied to another project or channel fails authentication.
* Read APIs return only a masked `credentials_hint` (e.g. `password ••••ab12`,
  `service account x@y.iam.gserviceaccount.com`). Secrets are never logged.
* Decryption happens only in the process that builds the provider adapter, only when the
  config version changes; the decrypted buffer is cleared after building.
* If decryption fails, the attempt fails **transiently** (`PROVIDER_CREDENTIALS_UNAVAILABLE`):
  nothing is sent with other credentials, and fixing the key deployment lets retries succeed.
* No fallback: a project without an enabled provider gets `PROVIDER_NOT_CONFIGURED`.
* FCM service accounts must use Google's `token_uri`, so a stored credential can't make
  NotifyKit send signed assertions to another host.

Rotation of the encryption key:

```sh
# 1. deploy with both keys, new one active
NOTIFYKIT_ENCRYPTION_KEYS="1:<old>,2:<new>"  NOTIFYKIT_ENCRYPTION_ACTIVE_KEY=2
# 2. re-encrypt every row with key 2
notifykit reencrypt
# 3. remove key 1 from the environment
```

## Tenant isolation

See [architecture.md § Tenant isolation](architecture.md#tenant-isolation). Summary: tenant
from the key only, strict body decoding (no `project_id`), `project_id` on every row with
composite foreign keys, every query by `(project_id, id)`, 404 for foreign resources, tasks
carry and re-verify `project_id`, credential ciphertext bound to the project.

Row-level security is **not** enabled; it can be added as defence in depth but does not
replace the scoped repositories.

## Input limits

| Limit | Value |
|---|---|
| Send / users body | 1 MiB |
| Management body | 64 KiB |
| Recipients / user_ids per send | 1000 |
| `html_body` / `body` / `data` | 256 KiB / 16 KiB / 16 KiB |
| User metadata | 8 KiB JSON object |
| `external_user_id` | 1–191 chars, no CR/LF/NUL |
| Idempotency-Key | 1–255 printable ASCII |
| Email headers | CR/LF rejected (header injection) |
| Rate limit | `NOTIFYKIT_RATE_LIMIT_RPS` / `_BURST` per project, **per replica** |

## Logging and privacy

* Access logs contain method, route pattern, status and duration — never headers, query
  strings or bodies.
* Recipients are masked in logs (`u***@example.com`, `abcd…wxyz`); message bodies are not logged.
* API log lines carry `request_id` and `project_id`; worker log lines carry `project_id` and notification/delivery IDs.
* `DELETE /users/{id}` removes recipient data; delivery rows are retained for audit with the
  recipient replaced by `[deleted]`.
* Retention: idempotency records 24 h (cleaned automatically). Notification retention is an
  operator policy — see [operations.md](operations.md#retention).

## Transport and infrastructure

* Terminate TLS at the ingress; NotifyKit itself listens on plain HTTP inside the network.
* PostgreSQL and Redis must be private. Use `sslmode=require` (default when using `DB_*`
  variables) / `REDIS_TLS=true` across untrusted networks.
* Give NotifyKit a database role that owns only its own database.
