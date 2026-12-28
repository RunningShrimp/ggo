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
    headers_json    TEXT       NOT NULL DEFAULT '{}',
    payload         BLOB       NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'pending'
                                CHECK (status IN ('pending', 'leased', 'published', 'dead_letter')),
    attempts        INTEGER     NOT NULL DEFAULT 0,
    max_attempts    INTEGER     NOT NULL DEFAULT 8,
    locked_by       TEXT        NOT NULL DEFAULT '',
    locked_until    TIMESTAMP,
    next_attempt_at TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z','now')),
    last_error      TEXT        NOT NULL DEFAULT '',
    created_at      TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z','now')),
    published_at    TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ggo_outbox_due
    ON ggo_outbox (next_attempt_at, created_at)
    WHERE status IN ('pending', 'leased');

CREATE TABLE IF NOT EXISTS ggo_inbox (
    consumer        TEXT        NOT NULL,
    idempotency_key TEXT        NOT NULL,
    expires_at      TIMESTAMP NOT NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z','now')),
    PRIMARY KEY (consumer, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_ggo_inbox_expires ON ggo_inbox (expires_at);
