-- +goose Up
-- Passwords for forge's own login (-auth forge). Only a salted PBKDF2 hash is
-- stored, with its parameters. A user with no row cannot sign in by password.
-- An admin sets each one with `forge password set`. That password is temporary:
-- with must_change set it opens no session, only the change to a new password.
CREATE TABLE user_passwords (
    user_id    BIGINT      PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    hash       TEXT        NOT NULL CHECK (hash <> ''),
    must_change BOOLEAN   NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE user_passwords;
