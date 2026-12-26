-- +goose Up
CREATE TABLE audit_events (
    id     BIGSERIAL   PRIMARY KEY,
    at     TIMESTAMPTZ NOT NULL,
    event  TEXT        NOT NULL,
    actor  TEXT        NOT NULL,
    repo   TEXT        NOT NULL,
    status INTEGER     NOT NULL,
    ip     TEXT        NOT NULL
);
CREATE INDEX audit_events_at_idx ON audit_events (at);

-- +goose Down
DROP TABLE audit_events;
