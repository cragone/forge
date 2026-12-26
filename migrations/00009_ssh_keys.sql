-- +goose Up
-- SSH public keys of users. Only the normalized key (type and base64 blob,
-- no comment) and its SHA-256 fingerprint are stored. The fingerprint is
-- unique across all users, so one key cannot be registered twice.
CREATE TABLE ssh_keys (
    id          BIGSERIAL   PRIMARY KEY,
    user_id     BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    fingerprint TEXT        NOT NULL UNIQUE,
    key_type    TEXT        NOT NULL,
    public_key  TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX ssh_keys_user_id_idx ON ssh_keys (user_id);

-- +goose Down
DROP TABLE ssh_keys;
