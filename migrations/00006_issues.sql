-- +goose Up
-- Issues per repo. Numbers count up per repo (see createIssue). Deleting a
-- repo, user or issue removes what hangs off it.
CREATE TABLE issues (
    id         BIGSERIAL   PRIMARY KEY,
    repo_id    BIGINT      NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    number     BIGINT      NOT NULL,
    title      TEXT        NOT NULL,
    body       TEXT        NOT NULL DEFAULT '',
    state      TEXT        NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closed')),
    author_id  BIGINT      NOT NULL REFERENCES users(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at  TIMESTAMPTZ,
    UNIQUE (repo_id, number)
);

CREATE TABLE issue_labels (
    issue_id BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    name     TEXT   NOT NULL,
    PRIMARY KEY (issue_id, name)
);

CREATE TABLE issue_assignees (
    issue_id BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    user_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (issue_id, user_id)
);

CREATE TABLE issue_comments (
    id         BIGSERIAL   PRIMARY KEY,
    issue_id   BIGINT      NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    author_id  BIGINT      NOT NULL REFERENCES users(id),
    body       TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX issue_comments_issue_id_idx ON issue_comments (issue_id);

-- +goose Down
DROP TABLE issue_comments;
DROP TABLE issue_assignees;
DROP TABLE issue_labels;
DROP TABLE issues;
