-- +goose Up
-- Members may push to a repo. The owner always may and has no row here.
CREATE TABLE repo_members (
    repo_id    BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (repo_id, user_id)
);

-- +goose Down
DROP TABLE repo_members;
