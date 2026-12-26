-- +goose Up
-- Access tokens move to their own table, so a user can hold several (each
-- with a label, an optional expiry, and a revocation time). Existing hashes
-- become tokens labelled "initial", which keeps current logins working.
CREATE TABLE tokens (
    id         BIGSERIAL   PRIMARY KEY,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT        NOT NULL UNIQUE,
    label      TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX tokens_user_id_idx ON tokens (user_id);

INSERT INTO tokens (user_id, token_hash, label, created_at)
    SELECT id, token_hash, 'initial', created_at FROM users;

ALTER TABLE users DROP COLUMN token_hash;
ALTER TABLE users ADD COLUMN is_admin    BOOLEAN     NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN disabled_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE users DROP COLUMN disabled_at;
ALTER TABLE users DROP COLUMN is_admin;
ALTER TABLE users ADD COLUMN token_hash TEXT;
-- Restore the newest unrevoked token per user. A user with none gets a
-- placeholder that no request can match, so the NOT NULL constraint holds.
UPDATE users SET token_hash = 'no-token-' || users.id::text;
UPDATE users SET token_hash = t.token_hash
    FROM (SELECT DISTINCT ON (user_id) user_id, token_hash
          FROM tokens WHERE revoked_at IS NULL
          ORDER BY user_id, id DESC) t
    WHERE t.user_id = users.id;
ALTER TABLE users ALTER COLUMN token_hash SET NOT NULL;
ALTER TABLE users ADD CONSTRAINT users_token_hash_key UNIQUE (token_hash);
DROP TABLE tokens;
