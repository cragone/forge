-- +goose Up
-- Outbound webhooks (management only; delivery is in a later migration).
-- The signing secret is sealed with AES-GCM under the key in
-- FORGE_WEBHOOK_KEY_FILE, because delivery has to sign with it. A hash cannot
-- do that. events, branches and paths are comma-separated lists.
CREATE TABLE webhooks (
    id                    BIGSERIAL   PRIMARY KEY,
    repo_id               BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    url                   TEXT        NOT NULL,
    events                TEXT        NOT NULL,
    branches              TEXT        NOT NULL DEFAULT '',
    paths                 TEXT        NOT NULL DEFAULT '',
    active                BOOLEAN     NOT NULL DEFAULT TRUE,
    secret_enc            TEXT        NOT NULL,
    previous_secret_enc   TEXT,
    previous_secret_until TIMESTAMPTZ,
    created_by_id         BIGINT      NOT NULL REFERENCES users(id),
    created_at            TIMESTAMPTZ NOT NULL,
    updated_at            TIMESTAMPTZ NOT NULL,
    CHECK ((previous_secret_enc IS NULL) = (previous_secret_until IS NULL))
);
CREATE INDEX webhooks_repo_id_idx ON webhooks (repo_id);

-- +goose Down
DROP TABLE webhooks;
