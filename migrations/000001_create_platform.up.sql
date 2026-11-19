-- NotifyKit v2 (central, multi-tenant) — 000001: platform tables.
--
-- This schema lives in NotifyKit's OWN central database. It is not
-- compatible with the v1 per-project schema; refuse to run on one.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.tables
        WHERE table_schema = current_schema() AND table_name = 'notifications'
    ) AND NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema() AND table_name = 'notifications' AND column_name = 'project_id'
    ) THEN
        RAISE EXCEPTION 'this database has v1 (per-project) notification tables; NotifyKit v2 needs its own central database (see docs/migration-from-current-notifykit.md)';
    END IF;
END $$;

-- A project is one tenant: one consuming application.
CREATE TABLE projects (
    id          TEXT PRIMARY KEY,
    slug        TEXT        NOT NULL UNIQUE,
    name        TEXT        NOT NULL,
    status      VARCHAR(20) NOT NULL DEFAULT 'ACTIVE',
    metadata    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT chk_projects_slug   CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    CONSTRAINT chk_projects_status CHECK (status IN ('ACTIVE', 'SUSPENDED'))
);

-- API keys: only an HMAC-SHA256 of the secret is stored (keyed with a
-- server-side pepper). The raw key is shown once.
CREATE TABLE project_api_keys (
    id                   TEXT PRIMARY KEY,
    project_id           TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name                 TEXT        NOT NULL,
    key_prefix           TEXT        NOT NULL,           -- e.g. "nk_live_" (not secret)
    key_last4            TEXT        NOT NULL,           -- for display only
    key_hash             BYTEA       NOT NULL UNIQUE,    -- HMAC-SHA256(pepper, raw key)
    hash_version         INTEGER     NOT NULL DEFAULT 1,
    scopes               TEXT[]      NOT NULL,
    environment          VARCHAR(10) NOT NULL,
    expires_at           TIMESTAMPTZ,
    last_used_at         TIMESTAMPTZ,
    revoked_at           TIMESTAMPTZ,
    rotated_from_key_id  TEXT,
    created_by           TEXT        NOT NULL,           -- "platform" or "key:<id>"
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT chk_api_keys_env CHECK (environment IN ('live', 'test')),
    CONSTRAINT chk_api_keys_scopes CHECK (cardinality(scopes) > 0),
    CONSTRAINT uq_api_keys_project_id UNIQUE (project_id, id)
);

CREATE INDEX idx_api_keys_project ON project_api_keys (project_id, created_at DESC);

-- Per-project notification types (replaces the process-wide registry).
CREATE TABLE project_notification_types (
    project_id  TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    type        VARCHAR(50) NOT NULL,
    category    VARCHAR(20) NOT NULL,
    mandatory   BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    PRIMARY KEY (project_id, type),
    CONSTRAINT chk_types_name     CHECK (type ~ '^[A-Z][A-Z0-9_]{0,49}$'),
    CONSTRAINT chk_types_category CHECK (category IN ('SECURITY', 'TRANSACTIONAL', 'MARKETING')),
    CONSTRAINT chk_types_marketing_optional CHECK (NOT (category = 'MARKETING' AND mandatory))
);

-- Per-project provider credentials, encrypted with AES-256-GCM. The
-- additional authenticated data binds each ciphertext to its project and
-- channel, so a row copied to another project cannot be decrypted.
CREATE TABLE project_provider_configs (
    id                      TEXT PRIMARY KEY,
    project_id              TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    channel                 VARCHAR(20) NOT NULL,
    provider                VARCHAR(30) NOT NULL,
    config                  JSONB       NOT NULL DEFAULT '{}'::jsonb,   -- non-secret settings
    encrypted_credentials   BYTEA       NOT NULL,
    encryption_key_version  INTEGER     NOT NULL,
    credentials_hint        TEXT        NOT NULL DEFAULT '',          -- masked, for display
    enabled                 BOOLEAN     NOT NULL DEFAULT TRUE,
    verification_status     VARCHAR(20) NOT NULL DEFAULT 'UNVERIFIED',
    verification_error      TEXT,
    verified_at             TIMESTAMPTZ,
    version                 INTEGER     NOT NULL DEFAULT 1,           -- bumped on every change
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_provider_configs_project_channel UNIQUE (project_id, channel),
    CONSTRAINT chk_provider_configs_channel CHECK (channel IN ('EMAIL', 'PUSH')),
    CONSTRAINT chk_provider_configs_provider CHECK (provider IN ('BREVO_SMTP', 'FIREBASE_FCM')),
    CONSTRAINT chk_provider_configs_verification CHECK (verification_status IN ('UNVERIFIED', 'VERIFIED', 'FAILED'))
);

-- Audit trail of key, provider, type and admin actions.
CREATE TABLE audit_logs (
    id           TEXT PRIMARY KEY,
    project_id   TEXT REFERENCES projects(id) ON DELETE CASCADE,
    actor        TEXT        NOT NULL,      -- "platform" or "key:<id>"
    action       TEXT        NOT NULL,      -- e.g. api_key.created
    target_type  TEXT        NOT NULL,
    target_id    TEXT        NOT NULL,
    metadata     JSONB       NOT NULL DEFAULT '{}'::jsonb,
    request_id   TEXT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_audit_logs_project ON audit_logs (project_id, created_at DESC);
