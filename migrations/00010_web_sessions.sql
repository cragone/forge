-- +goose Up
-- Browser sessions for the web UI. The cookie holds a random token; only its
-- SHA-256 hash is stored. A session ends at expires_at, when revoked, or when
-- its user is disabled. Deleting a user removes their sessions.
CREATE TABLE web_sessions (
    id         BIGSERIAL   PRIMARY KEY,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT        NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX web_sessions_user_id_idx ON web_sessions (user_id);

-- +goose Down
DROP TABLE web_sessions;
