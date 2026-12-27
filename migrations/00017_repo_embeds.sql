-- +goose Up
-- Embeds: external pages an owner lists on a repo's Runners tab. Forge only
-- stores the title and the URL. It never fetches or calls the page.
CREATE TABLE repo_embeds (
    id         BIGSERIAL   PRIMARY KEY,
    repo_id    BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    title      TEXT        NOT NULL CHECK (char_length(title) BETWEEN 1 AND 120),
    url        TEXT        NOT NULL CHECK (char_length(url) BETWEEN 1 AND 2048),
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX repo_embeds_repo_idx ON repo_embeds (repo_id);

-- +goose Down
DROP TABLE repo_embeds;
