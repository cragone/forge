-- +goose Up
-- Repo secrets: deploy tokens and API keys that the owner sets, rotates and
-- reads. value_enc is the value sealed with AES-GCM under the webhook key
-- (FORGE_WEBHOOK_KEY_FILE). A deleted secret stays as a tombstone (deleted_at
-- set, value_enc NULL) so the removal can be reported. A set on the name
-- revives the row.
CREATE TABLE repo_secrets (
    id          BIGSERIAL   PRIMARY KEY,
    repo_id     BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    name        TEXT        NOT NULL,
    value_enc   TEXT,
    created_at  TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL,
    deleted_at  TIMESTAMPTZ,
    UNIQUE (repo_id, name),
    CHECK ((deleted_at IS NULL) = (value_enc IS NOT NULL))
);

-- The audit entry for a secret action names the secret. Never its value.
ALTER TABLE audit_events ADD COLUMN subject TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE audit_events DROP COLUMN subject;
DROP TABLE repo_secrets;
