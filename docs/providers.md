# Providers

Each project configures **its own** provider per channel with a management key. A send
request only chooses channels (`EMAIL`, `PUSH`); it never carries credentials.

| Channel | Provider | State |
|---|---|---|
| `EMAIL` | `BREVO_SMTP` (any STARTTLS SMTP server) | Implemented |
| `PUSH` | `FIREBASE_FCM` (HTTP v1, service account) | Implemented; tested against a fake FCM API, not yet against real Firebase |
| `EMAIL` | SendGrid, Amazon SES | Planned (add an adapter + `provider.Factory` case; use cases don't change) |

## Brevo SMTP

```http
PUT /api/v1/project/providers/email
Authorization: Bearer <management key>

{
  "provider": "BREVO_SMTP",
  "settings": {
    "host": "smtp-relay.brevo.com",
    "port": 587,
    "username": "your-brevo-smtp-login",
    "from_email": "no-reply@your-domain.com",
    "from_name": "Your App"
  },
  "credentials": { "password": "xsmtpsib-…" },
  "enabled": true
}
```

`host` defaults to `smtp-relay.brevo.com`, `port` to `587`. STARTTLS (TLS ≥ 1.2) is required.
SMTP errors: 4xx → `TRANSIENT`, 5xx → `PERMANENT`, timeouts → `AMBIGUOUS`.

## Firebase Cloud Messaging

```http
PUT /api/v1/project/providers/push

{
  "provider": "FIREBASE_FCM",
  "settings": { "firebase_project_id": "my-firebase-project" },
  "credentials": { "service_account_json": { "type": "service_account", "project_id": "…",
                   "private_key": "-----BEGIN PRIVATE KEY-----…", "client_email": "…",
                   "token_uri": "https://oauth2.googleapis.com/token" } }
}
```

`service_account_json` may be the object or the file contents as a string. The service
account needs the *Firebase Cloud Messaging API Admin* role. Access tokens are cached until
a minute before expiry.

| FCM response | Classification |
|---|---|
| `UNREGISTERED` / 404 | `PERMANENT` `FCM_UNREGISTERED` — device deactivated |
| 429 / `QUOTA_EXCEEDED`, 5xx / `UNAVAILABLE` / `INTERNAL` | `TRANSIENT` (honours `Retry-After`) |
| 401/403, `THIRD_PARTY_AUTH_ERROR`, `SENDER_ID_MISMATCH` | `PERMANENT` `FCM_AUTH` |
| other 4xx | `PERMANENT` `FCM_INVALID_REQUEST` |
| timeout after request sent | `AMBIGUOUS` |

Push `data` is the notification's `data` with non-string values JSON-encoded, plus `notification_id`.

## Verify, inspect, disable

```http
POST   /api/v1/project/providers/email/test     → verification_status VERIFIED | FAILED
GET    /api/v1/project/providers                → masked metadata only
PUT    …/providers/email  {"…", "enabled": false}
DELETE /api/v1/project/providers/email
```

The test performs SMTP STARTTLS + AUTH (no email sent) or a Google OAuth token exchange. The
result is stored on the configuration **version** that was tested.

## Versions and rotation

* Every `PUT` replaces the channel's configuration, increments `version` and resets
  verification to `UNVERIFIED`.
* Each delivery attempt records `provider_type`, `provider_config_id` and
  `provider_config_version`, so history stays accurate across rotations.
* Workers resolve the configuration at send time and rebuild their cached adapter when the
  version or encryption key version changes — no restart needed.
* To rotate a Brevo key or Firebase service account: `PUT` the new credentials, `POST …/test`,
  then revoke the old credential at the provider.

## Errors without a provider

| Situation | Result |
|---|---|
| No configuration for the channel | `FAILED`, attempt `error_code` `PROVIDER_NOT_CONFIGURED` |
| `enabled: false` | `FAILED`, `PROVIDER_DISABLED` |
| Credentials can't be decrypted on this worker | `RETRYING`, `PROVIDER_CREDENTIALS_UNAVAILABLE` |
| Stored configuration invalid | `FAILED`, `PROVIDER_CONFIG_INVALID` |

There is never a fallback to another project's or a global provider.
