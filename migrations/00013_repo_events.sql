-- +goose Up
-- Webhook event outbox. Each repo has its own gap-free event sequence,
-- counted in repos.event_seq. Events are written in the same transaction as the
-- change they describe, so an event exists exactly when its change committed.
-- Events are kept 30 days (see eventRetentionLoop).
ALTER TABLE repos ADD COLUMN event_seq BIGINT NOT NULL DEFAULT 0;

CREATE TABLE repo_events (
    id          TEXT        PRIMARY KEY,
    repo_id     BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    seq         BIGINT      NOT NULL CHECK (seq > 0),
    type        TEXT        NOT NULL,
    payload     JSONB       NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL,
    UNIQUE (repo_id, seq)
);
CREATE INDEX repo_events_created_at_idx ON repo_events (created_at);

-- +goose Down
DROP TABLE repo_events;
ALTER TABLE repos DROP COLUMN event_seq;
