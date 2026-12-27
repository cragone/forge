-- +goose Up
-- Embed allow-list: the https origins that repo embeds may use, and that the
-- UI's CSP lists in frame-src. Managed with `forge -embed-origin-add`,
-- `-embed-origin-remove` and `-embed-origin-list` on the server. Empty by
-- default, which turns embeds off.
CREATE TABLE embed_origins (
    id         BIGSERIAL   PRIMARY KEY,
    origin     TEXT        NOT NULL UNIQUE CHECK (char_length(origin) BETWEEN 1 AND 300),
    created_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE embed_origins;
