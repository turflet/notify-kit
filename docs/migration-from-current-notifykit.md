# Migration from notifykit v1

v1 was a Go **library** (`notifykit.New(cfg)` inside each application) or a **standalone
service per project**, always using the **project's own database** and reading its `users`
table. v2 is **one central multi-tenant service** with its own database. The v1 code is
preserved in git history (commit `v1: per-project notifykit (baseline)`).

## Phase 0 audit (what v1 actually was)

| Area | v1 source | v2 |
|---|---|---|
| Deployment | Library in each app, or one service per project | One central service, roles `api` / `worker` |
| Database | Project's DB, tables without `project_id` | NotifyKit-owned DB, `project_id` everywhere, composite FKs |
| Tenant | Process config `ProjectID` (only a queue prefix) | Authenticated from the API key |
| Users | SQL join on the client's `users` table (`UserSource`) | `project_users` by `external_user_id`, synced or snapshotted |
| Auth | Host's `HTTP.UserID` callback; standalone: shared token + trusted `X-User-ID` | Per-project hashed API keys with scopes, rotation, revocation |
| Admin | `Admin.IDs` / `IsAdmin` callback | Management scopes; platform token for operators |
| Provider credentials | One SMTP config per process (env) | Encrypted per project and channel |
| Push | Interface only, no adapter | FCM HTTP v1 adapter |
| Types | Process-wide registry | Per project (`project_notification_types`) with categories |
| Consent | Missing preference = enabled for all types | Missing preference = **off** for `MARKETING` |
| Routes | `/api/v1/notification/*` (admin), `/api/v1/notifications/*` (user JWT) | See [api.md](api.md) |
| Error envelope | `{"success":false,"error":"msg"}` | `{"success":false,"data":null,"error":{code,message,details,request_id}}` |
| Idempotency | none | `Idempotency-Key` on send |
| Kept unchanged | outbox, claim tokens, leases, heartbeats, retry cycles, retry scheduler, DLQ + manual retry, attempt history, error classification, Brevo SMTP adapter | ✓ (now tenant-scoped) |

Removed (explicitly, not silently): the Go library facade (`notifykit.New` for embedding),
`UserSource` / client-users-table access, `HTTP.UserID` and `Admin.IDs` callbacks, the
per-project standalone command, and the unused, unscoped template interfaces (templates are
planned again as project-scoped).

## Breaking API changes

| v1 | v2 |
|---|---|
| `POST /api/v1/notification/send` (admin JWT) | `POST /api/v1/notifications` (server key) |
| `GET /api/v1/notifications` (user JWT inbox) | `GET /api/v1/users/{uid}/inbox` (server key; your backend authenticates the user) |
| `PATCH /api/v1/notifications/{id}/read` | `PATCH /api/v1/users/{uid}/inbox/{id}/read` |
| `PATCH /api/v1/notifications/read-all` | `POST /api/v1/users/{uid}/inbox/read-all` |
| `GET/PUT /api/v1/notifications/preferences` | `GET/PUT /api/v1/users/{uid}/preferences` |
| `POST /api/v1/notifications/devices` | `POST /api/v1/users/{uid}/devices` |
| `DELETE /api/v1/notifications/devices/{id}` | `DELETE /api/v1/users/{uid}/devices/{id}` |
| `GET /api/v1/notification/dead-letter-deliveries[/{id}]` | `GET /api/v1/admin/dlq[/{id}]` |
| `POST /api/v1/notification/dead-letters/{id}/retry` | `POST /api/v1/admin/dlq/{id}/retry` |
| `target` required | `recipients` (snapshots) or `target` |

## Cutover plan (Phase 6)

Not executed — this is the plan for moving go-auth-ddd (or any v1 deployment).

1. **Deploy v2 next to v1.** New database, `notifykit migrate`, workers + API. v1 keeps running.
2. **Register the project.** `POST /api/v1/platform/projects {"slug":"go-auth-ddd"}`; store
   both keys in go-auth-ddd's secret manager. Configure its Brevo credentials with
   `PUT /api/v1/project/providers/email` and run `…/test`. Keep the same 8 types (the default).
3. **Sync users.** One-off job in go-auth-ddd: for every user `PUT /api/v1/users/{id}` with
   email and name; afterwards call it on sign-up / email change (or rely on `recipients`
   snapshots in each send).
4. **Copy preferences and devices** (optional, keeps user choices). From the v1 database:

   ```sql
   -- run against v1, load into v2 with the project's id substituted
   COPY (SELECT user_id, type, email_enabled, push_enabled FROM notification_preferences) TO STDOUT CSV;
   COPY (SELECT user_id, fcm_token, platform, is_active FROM user_devices) TO STDOUT CSV;
   ```
   ```sql
   -- v2, inside one transaction, after creating staging tables from the CSVs
   INSERT INTO project_users (project_id, external_user_id)
     SELECT :project_id, user_id FROM staging_prefs UNION SELECT :project_id, user_id FROM staging_devices
     ON CONFLICT DO NOTHING;
   INSERT INTO notification_preferences (project_id, user_id, type, email_enabled, push_enabled)
     SELECT :project_id, user_id, type, email_enabled, push_enabled FROM staging_prefs;
   INSERT INTO user_devices (id, project_id, user_id, fcm_token, platform, is_active)
     SELECT gen_random_uuid()::text, :project_id, user_id, fcm_token, platform, is_active FROM staging_devices
     ON CONFLICT (project_id, fcm_token) DO NOTHING;
   ```
   Note: v1 treated a missing MARKETING preference as consent. v2 does not — to keep v1
   behaviour for existing users you must insert explicit opt-in rows, which is a product/legal
   decision, not a technical default.
5. **History (optional).** Old notifications/deliveries can stay in the v1 database for audit;
   copying them is possible with the same pattern (add `project_id`), but is not needed for
   sending.
6. **Switch sends** in go-auth-ddd from the in-process module to the REST API behind a feature
   flag; pilot with one notification type (e.g. `ORDER_CREATED`), compare delivery outcomes.
7. **Switch inbox/preferences/devices** routes in go-auth-ddd to proxy to v2 (go-auth-ddd
   authenticates its JWT, then calls `/api/v1/users/{its user id}/…`).
8. **Drain v1:** stop v1 sends, let its outbox and retries finish, check
   `SELECT status, COUNT(*) FROM notification_deliveries GROUP BY 1` has no
   `PENDING/PROCESSING/RETRYING`, then stop v1 workers.
9. **Rollback:** until step 8, flip the feature flag back; v1 is untouched.
10. Back up both databases before steps 4–8. Verify counts per project after every copy.
