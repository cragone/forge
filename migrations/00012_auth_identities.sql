-- +goose Up
-- Links a login-gate identity to one forge user. Only linked
-- identities can open a browser session. An admin makes each link with
-- `forge identity link`. Nothing links by email. Each side is unique: one
-- identity maps to one forge user, and one forge user has one identity.
CREATE TABLE auth_identities (
    id         BIGSERIAL   PRIMARY KEY,
    identity   TEXT        NOT NULL UNIQUE CHECK (identity <> ''),
    user_id    BIGINT      NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    linked_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE auth_identities;
