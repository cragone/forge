-- +goose Up
-- Pull requests. A pull request is also a row in issues: it shares the repo's
-- number space, its comments (issue_comments) and its author and title. It has
-- no kanban card. Its state is issues.state, plus merged_at once it is merged.
-- Deleting the issue, or the repo, removes the pull request.
CREATE TABLE pull_requests (
    issue_id          BIGINT      PRIMARY KEY REFERENCES issues(id) ON DELETE CASCADE,
    repo_id           BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    head_ref          TEXT        NOT NULL,
    base_ref          TEXT        NOT NULL,
    merged_at         TIMESTAMPTZ,
    merged_by_id      BIGINT      REFERENCES users(id),
    merge_strategy    TEXT        CHECK (merge_strategy IN ('merge', 'squash', 'ff-only')),
    merge_commit      TEXT,
    merged_base_sha   TEXT,
    merged_head_sha   TEXT,
    CHECK ((merged_at IS NULL) = (merge_commit IS NULL))
);
CREATE INDEX pull_requests_repo_id_idx ON pull_requests (repo_id);

-- +goose Down
DROP TABLE pull_requests;
