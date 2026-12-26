-- +goose Up
-- Repo description and visibility. Existing repos become public, as before.
ALTER TABLE repos ADD COLUMN description TEXT    NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN is_private BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE repos DROP COLUMN is_private;
ALTER TABLE repos DROP COLUMN description;
