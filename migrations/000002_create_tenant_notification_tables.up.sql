-- NotifyKit v2 — 000002: tenant-owned notification tables.
--
-- Same tables/columns as v1 plus project_id NOT NULL everywhere. Every
-- parent has UNIQUE (project_id, id) and every child references it with a
-- composite foreign key, so a row can never point at another project's
-- parent. user_id is the client's external user ID.

-- Recipients synced or snapshotted by client backends.
CREATE TABLE project_users (
    project_id        TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    external_user_id  TEXT        NOT NULL,
    email             TEXT,
    name              TEXT,
    locale            VARCHAR(20),
    metadata          JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    PRIMARY KEY (project_id, external_user_id),
    CONSTRAINT chk_project_users_id CHECK (length(external_user_id) BETWEEN 1 AND 191),
    CONSTRAINT chk_project_users_metadata CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE TABLE notifications (
    id               TEXT PRIMARY KEY,
    project_id       TEXT         NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    type             VARCHAR(50)  NOT NULL,
    title            TEXT,
    body             TEXT,
    email_subject    TEXT,
    html_body        TEXT,
    target_type      VARCHAR(30)  NOT NULL,
    target_user_ids  JSONB        NOT NULL DEFAULT '[]'::jsonb,
    channels         JSONB        NOT NULL,
    priority         VARCHAR(20)  NOT NULL,
    metadata         JSONB        NOT NULL DEFAULT '{}'::jsonb,
    scheduled_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_notifications_project_id UNIQUE (project_id, id),
    CONSTRAINT chk_notifications_target_type
        CHECK (target_type IN ('ALL_USERS', 'SINGLE_USER', 'SELECTED_USERS', 'SEGMENT')),
    CONSTRAINT chk_notifications_priority CHECK (priority IN ('HIGH', 'NORMAL', 'LOW')),
    CONSTRAINT chk_notifications_channels
        CHECK (jsonb_typeof(channels) = 'array' AND jsonb_array_length(channels) > 0),
    CONSTRAINT chk_notifications_target_user_ids CHECK (jsonb_typeof(target_user_ids) = 'array')
);

-- Project notification list (keyset by created_at, id).
CREATE INDEX idx_notifications_project_created ON notifications (project_id, created_at DESC, id DESC);


CREATE TABLE notification_deliveries (
    id                       TEXT PRIMARY KEY,
    project_id               TEXT        NOT NULL,
    notification_id          TEXT        NOT NULL,
    user_id                  TEXT        NOT NULL,   -- external_user_id
    channel                  VARCHAR(20) NOT NULL,
    status                   VARCHAR(20) NOT NULL DEFAULT 'PENDING',
    recipient                TEXT        NOT NULL,   -- email snapshot or FCM token
    provider_id              TEXT,
    failure_reason           TEXT,
    attempt_count            INTEGER     NOT NULL DEFAULT 0,
    retry_cycle              INTEGER     NOT NULL DEFAULT 0,
    next_retry_at            TIMESTAMPTZ,
    processing_started_at    TIMESTAMPTZ,
    processing_token         UUID,
    sent_at                  TIMESTAMPTZ,
    delivered_at             TIMESTAMPTZ,
    dead_lettered_at         TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_deliveries_project_id UNIQUE (project_id, id),
    CONSTRAINT fk_deliveries_notification
        FOREIGN KEY (project_id, notification_id) REFERENCES notifications (project_id, id) ON DELETE CASCADE,
    CONSTRAINT chk_delivery_channel CHECK (channel IN ('EMAIL', 'PUSH')),
    CONSTRAINT chk_delivery_status CHECK (status IN ('PENDING', 'PROCESSING', 'RETRYING', 'ACCEPTED',
                                                     'DELIVERED', 'FAILED', 'CANCELLED', 'UNKNOWN')),
    CONSTRAINT chk_delivery_attempt_count CHECK (attempt_count >= 0),
    CONSTRAINT chk_delivery_retry_cycle CHECK (retry_cycle >= 0)
);

CREATE INDEX idx_deliveries_project_notification ON notification_deliveries (project_id, notification_id);
CREATE INDEX idx_deliveries_project_user ON notification_deliveries (project_id, user_id, created_at DESC);
-- Retry scheduler (platform-wide scan): due RETRYING / expired PROCESSING.
CREATE INDEX idx_deliveries_retrying_due ON notification_deliveries (next_retry_at) WHERE status = 'RETRYING';
CREATE INDEX idx_deliveries_processing_started ON notification_deliveries (processing_started_at) WHERE status = 'PROCESSING';
-- Per-project DLQ listing.
CREATE INDEX idx_deliveries_project_dead_lettered ON notification_deliveries (project_id, dead_lettered_at DESC, id DESC)
    WHERE dead_lettered_at IS NOT NULL;


CREATE TABLE notification_delivery_attempts (
    id                        TEXT PRIMARY KEY,
    project_id                TEXT        NOT NULL,
    delivery_id               TEXT        NOT NULL,
    attempt_number            INTEGER     NOT NULL,
    retry_cycle               INTEGER     NOT NULL DEFAULT 0,
    status                    VARCHAR(20) NOT NULL,
    provider_type             VARCHAR(30),
    provider_config_id        TEXT,
    provider_config_version   INTEGER,
    provider_id               TEXT,
    error_code                TEXT,
    error_message             TEXT,
    attempted_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT fk_attempts_delivery
        FOREIGN KEY (project_id, delivery_id) REFERENCES notification_deliveries (project_id, id) ON DELETE CASCADE,
    CONSTRAINT chk_attempt_number CHECK (attempt_number > 0),
    CONSTRAINT chk_attempt_status CHECK (status IN ('PROCESSING', 'ACCEPTED', 'FAILED')),
    CONSTRAINT chk_attempt_retry_cycle CHECK (retry_cycle >= 0),
    CONSTRAINT uq_delivery_attempt_number UNIQUE (delivery_id, attempt_number)
);

CREATE INDEX idx_attempts_delivery_cycle ON notification_delivery_attempts (delivery_id, retry_cycle, attempt_number);


-- Transactional outbox. Claimed platform-wide by the outbox worker; every
-- event carries its project.
CREATE TABLE notification_outbox_events (
    id                     TEXT PRIMARY KEY,
    project_id             TEXT         NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    event_type             VARCHAR(100) NOT NULL,
    aggregate_id           TEXT         NOT NULL,
    payload                JSONB        NOT NULL,
    status                 VARCHAR(20)  NOT NULL DEFAULT 'PENDING',
    attempts               INTEGER      NOT NULL DEFAULT 0,
    next_retry_at          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    last_error             TEXT,
    processing_started_at  TIMESTAMPTZ,
    processing_token       UUID,
    created_at             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    processed_at           TIMESTAMPTZ,

    CONSTRAINT chk_outbox_status CHECK (status IN ('PENDING', 'PROCESSING', 'PROCESSED', 'FAILED')),
    CONSTRAINT chk_outbox_attempts CHECK (attempts >= 0),
    CONSTRAINT chk_outbox_processing_token CHECK (
        (status = 'PROCESSING' AND processing_token IS NOT NULL AND processing_started_at IS NOT NULL)
        OR (status <> 'PROCESSING' AND processing_token IS NULL))
);

CREATE INDEX idx_outbox_due ON notification_outbox_events (next_retry_at, created_at) WHERE status = 'PENDING';
CREATE INDEX idx_outbox_processing_lease ON notification_outbox_events (processing_started_at) WHERE status = 'PROCESSING';
CREATE INDEX idx_outbox_failed ON notification_outbox_events (updated_at DESC) WHERE status = 'FAILED';


CREATE TABLE user_notifications (
    project_id       TEXT        NOT NULL,
    user_id          TEXT        NOT NULL,
    notification_id  TEXT        NOT NULL,
    read_at          TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    PRIMARY KEY (project_id, user_id, notification_id),
    CONSTRAINT fk_inbox_notification
        FOREIGN KEY (project_id, notification_id) REFERENCES notifications (project_id, id) ON DELETE CASCADE
);

CREATE INDEX idx_inbox_list ON user_notifications (project_id, user_id, created_at DESC, notification_id DESC);
CREATE INDEX idx_inbox_unread ON user_notifications (project_id, user_id) WHERE read_at IS NULL;


-- A missing row means: default for the type's category. MARKETING
-- defaults to OFF (explicit opt-in); others default to ON.
CREATE TABLE notification_preferences (
    project_id     TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    user_id        TEXT        NOT NULL,
    type           VARCHAR(50) NOT NULL,
    email_enabled  BOOLEAN     NOT NULL,
    push_enabled   BOOLEAN     NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    PRIMARY KEY (project_id, user_id, type)
);


-- FCM tokens are unique per project: the same token re-registered for
-- another user of the same project moves to that user.
CREATE TABLE user_devices (
    id            TEXT PRIMARY KEY,
    project_id    TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    user_id       TEXT        NOT NULL,
    fcm_token     TEXT        NOT NULL,
    platform      VARCHAR(20) NOT NULL,
    is_active     BOOLEAN     NOT NULL DEFAULT TRUE,
    last_used_at  TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_devices_project_token UNIQUE (project_id, fcm_token),
    CONSTRAINT chk_devices_platform CHECK (platform IN ('ANDROID', 'IOS', 'WEB'))
);

CREATE INDEX idx_devices_project_user_active ON user_devices (project_id, user_id) WHERE is_active = TRUE;


-- Client-facing idempotency for POST /notifications.
CREATE TABLE idempotency_keys (
    project_id       TEXT        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    idempotency_key  TEXT        NOT NULL,
    request_hash     TEXT        NOT NULL,
    notification_id  TEXT        NOT NULL,
    status_code      INTEGER     NOT NULL,
    response         JSONB       NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at       TIMESTAMPTZ NOT NULL,

    PRIMARY KEY (project_id, idempotency_key),
    CONSTRAINT chk_idempotency_key CHECK (length(idempotency_key) BETWEEN 1 AND 255)
);

CREATE INDEX idx_idempotency_expires ON idempotency_keys (expires_at);
