CREATE TABLE IF NOT EXISTS ggo_outbox (
    id              TEXT        PRIMARY KEY,
    aggregate_id    TEXT        NOT NULL,
    tenant          TEXT        NOT NULL DEFAULT '',
    topic           TEXT        NOT NULL,
    msg_key         TEXT        NOT NULL DEFAULT '',
    event_type      TEXT        NOT NULL DEFAULT '',
    source          TEXT        NOT NULL DEFAULT '',
    subject         TEXT        NOT NULL DEFAULT '',
    content_type    TEXT        NOT NULL DEFAULT 'application/json',
    idempotency_key TEXT        NOT NULL DEFAULT '',
    traceparent     TEXT        NOT NULL DEFAULT '',
    headers_json    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    payload         BYTEA       NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'pending'
                                CHECK (status IN ('pending', 'leased', 'published', 'dead_letter')),
    attempts        INTEGER     NOT NULL DEFAULT 0,
    max_attempts    INTEGER     NOT NULL DEFAULT 8,
    locked_by       TEXT        NOT NULL DEFAULT '',
    locked_until    TIMESTAMPTZ,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT        NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    published_at    TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_ggo_outbox_due
    ON ggo_outbox (next_attempt_at, created_at)
    WHERE status IN ('pending', 'leased');

CREATE INDEX IF NOT EXISTS idx_ggo_outbox_leased
    ON ggo_outbox (status, locked_until)
    WHERE status = 'leased';

CREATE TABLE IF NOT EXISTS ggo_inbox (
    consumer        TEXT        NOT NULL,
    idempotency_key TEXT        NOT NULL,
    expires_at      TIMESTAMPTZ NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (consumer, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_ggo_inbox_expires ON ggo_inbox (expires_at);
