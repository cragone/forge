-- +goose Up
-- Delivery of webhook events. A delivery row is queued in the same transaction
-- as the event it sends (see queueDeliveries). The worker sends each hook's
-- rows one at a time in seq order. Attempts are logged for 30 days.
ALTER TABLE webhooks
    ADD COLUMN consecutive_failures INT NOT NULL DEFAULT 0,
    ADD COLUMN failing_since        TIMESTAMPTZ,
    ADD COLUMN last_success_at      TIMESTAMPTZ,
    ADD COLUMN disabled_at          TIMESTAMPTZ,
    ADD COLUMN disabled_reason      TEXT;

CREATE TABLE webhook_deliveries (
    id              BIGSERIAL   PRIMARY KEY,
    webhook_id      BIGINT      NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
    repo_event_id   TEXT        REFERENCES repo_events(id) ON DELETE CASCADE,
    event_id        TEXT        NOT NULL,
    event_type      TEXT        NOT NULL,
    seq             BIGINT      NOT NULL,
    body            TEXT,
    state           TEXT        NOT NULL CHECK (state IN ('pending', 'delivered', 'failed')),
    attempts        INT         NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    last_status     INT,
    last_error      TEXT,
    created_at      TIMESTAMPTZ NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL,
    UNIQUE (webhook_id, event_id),
    -- A ping has no feed event and carries its own body. An event delivery is rebuilt from repo_events.
    CHECK ((repo_event_id IS NULL) = (body IS NOT NULL))
);
CREATE INDEX webhook_deliveries_queue_idx ON webhook_deliveries (webhook_id, state, seq);
CREATE INDEX webhook_deliveries_created_at_idx ON webhook_deliveries (created_at);

CREATE TABLE webhook_attempts (
    id            BIGSERIAL   PRIMARY KEY,
    delivery_id   BIGINT      NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
    attempt       INT         NOT NULL,
    at            TIMESTAMPTZ NOT NULL,
    status        INT         NOT NULL,
    duration_ms   INT         NOT NULL,
    error         TEXT        NOT NULL DEFAULT '',
    response_body TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX webhook_attempts_delivery_idx ON webhook_attempts (delivery_id);

-- +goose Down
DROP TABLE webhook_attempts;
DROP TABLE webhook_deliveries;
ALTER TABLE webhooks
    DROP COLUMN consecutive_failures,
    DROP COLUMN failing_since,
    DROP COLUMN last_success_at,
    DROP COLUMN disabled_at,
    DROP COLUMN disabled_reason;
