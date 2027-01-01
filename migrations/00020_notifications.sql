-- +goose Up
-- Notifications: runner report keys, card reminders, per-user rules, the
-- notifications they produce, and the browsers that receive them.
CREATE TABLE report_keys (
    id           BIGSERIAL   PRIMARY KEY,
    repo_id      BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    name         TEXT        NOT NULL,
    key_hash     TEXT        NOT NULL UNIQUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ NULL,
    UNIQUE (repo_id, name)
);

-- One row per repo that changed the defaults (reminderSettings).
CREATE TABLE repo_reminders (
    repo_id  BIGINT  PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
    days     TEXT    NOT NULL,
    overdue  BOOLEAN NOT NULL,
    hour     INTEGER NOT NULL,
    timezone TEXT    NOT NULL
);

-- What has been reminded, so each reminder fires once per card and date.
CREATE TABLE card_reminders_sent (
    card_id BIGINT NOT NULL REFERENCES board_cards(id) ON DELETE CASCADE,
    due     DATE   NOT NULL,
    kind    TEXT   NOT NULL,
    PRIMARY KEY (card_id, due, kind)
);

CREATE TABLE notify_rules (
    id         BIGSERIAL   PRIMARY KEY,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    repo_id    BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    events     TEXT        NOT NULL,
    context    TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX notify_rules_repo_idx ON notify_rules (repo_id);

CREATE TABLE notifications (
    id              BIGSERIAL   PRIMARY KEY,
    user_id         BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    repo_id         BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    type            TEXT        NOT NULL,
    title           TEXT        NOT NULL,
    body            TEXT        NOT NULL,
    url             TEXT        NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL,
    read_at         TIMESTAMPTZ NULL,
    pushed          BOOLEAN     NOT NULL DEFAULT false,
    attempts        INTEGER     NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX notifications_user_idx ON notifications (user_id, id DESC);
CREATE INDEX notifications_due_idx ON notifications (next_attempt_at) WHERE NOT pushed;

CREATE TABLE push_subscriptions (
    id         BIGSERIAL   PRIMARY KEY,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    endpoint   TEXT        NOT NULL UNIQUE,
    p256dh     TEXT        NOT NULL,
    auth       TEXT        NOT NULL,
    label      TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- The server's Web Push (VAPID) key, sealed with the webhook key.
CREATE TABLE push_keys (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    private_enc TEXT    NOT NULL
);

-- +goose Down
DROP TABLE push_keys;
DROP TABLE push_subscriptions;
DROP TABLE notifications;
DROP TABLE notify_rules;
DROP TABLE card_reminders_sent;
DROP TABLE repo_reminders;
DROP TABLE report_keys;
