-- +goose Up
-- Review threads on pull requests. Every pull request comment belongs to a
-- thread. A general thread has no path. A line thread is pinned to lines of one
-- file as it was at anchor_sha: the head commit for side 'new', the merge base
-- for side 'old'. Comments on plain issues have no thread.
CREATE TABLE review_threads (
    id             BIGSERIAL   PRIMARY KEY,
    issue_id       BIGINT      NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    author_id      BIGINT      NOT NULL REFERENCES users(id),
    path           TEXT,
    side           TEXT        CHECK (side IN ('old', 'new')),
    start_line     INTEGER,
    line           INTEGER,
    anchor_sha     TEXT,
    snippet        TEXT,
    resolved_at    TIMESTAMPTZ,
    resolved_by_id BIGINT      REFERENCES users(id),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (num_nulls(path, side, start_line, line, anchor_sha, snippet) IN (0, 6)),
    CHECK (start_line >= 1 AND line >= start_line),
    CHECK ((resolved_at IS NULL) = (resolved_by_id IS NULL))
);
CREATE INDEX review_threads_issue_id_idx ON review_threads (issue_id);

ALTER TABLE issue_comments ADD COLUMN thread_id BIGINT REFERENCES review_threads(id) ON DELETE CASCADE;
CREATE INDEX issue_comments_thread_id_idx ON issue_comments (thread_id);

-- Each existing pull request comment starts its own general thread.
ALTER TABLE review_threads ADD COLUMN source_comment_id BIGINT;
INSERT INTO review_threads (issue_id, author_id, created_at, source_comment_id)
    SELECT c.issue_id, c.author_id, c.created_at, c.id
    FROM issue_comments c JOIN pull_requests p ON p.issue_id = c.issue_id
    ORDER BY c.id;
UPDATE issue_comments c SET thread_id = t.id FROM review_threads t WHERE t.source_comment_id = c.id;
ALTER TABLE review_threads DROP COLUMN source_comment_id;

-- Files a user marked as viewed. The mark holds while the file's blob is the
-- one they saw.
CREATE TABLE review_viewed (
    issue_id BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    user_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    path     TEXT   NOT NULL,
    blob_sha TEXT   NOT NULL,
    PRIMARY KEY (issue_id, user_id, path)
);

-- +goose Down
DROP TABLE review_viewed;
ALTER TABLE issue_comments DROP COLUMN thread_id;
DROP TABLE review_threads;
