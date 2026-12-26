-- +goose Up
-- Kanban boards: one per repo, with ordered columns and one card per issue.
-- Positions are unique within their column or board, checked at commit so a
-- reorder can swap two rows in one transaction. A card's ISO week is derived
-- from scheduled_for, not stored.
CREATE TABLE boards (
    id         BIGSERIAL   PRIMARY KEY,
    repo_id    BIGINT      NOT NULL UNIQUE REFERENCES repos(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE board_columns (
    id       BIGSERIAL PRIMARY KEY,
    board_id BIGINT    NOT NULL REFERENCES boards(id) ON DELETE CASCADE,
    name     TEXT      NOT NULL,
    position INTEGER   NOT NULL,
    UNIQUE (board_id, name),
    UNIQUE (board_id, position) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE board_cards (
    id            BIGSERIAL PRIMARY KEY,
    board_id      BIGINT    NOT NULL REFERENCES boards(id) ON DELETE CASCADE,
    -- RESTRICT: a column with cards cannot be dropped; the API moves them first.
    column_id     BIGINT    NOT NULL REFERENCES board_columns(id) ON DELETE RESTRICT,
    issue_id      BIGINT    NOT NULL UNIQUE REFERENCES issues(id) ON DELETE CASCADE,
    position      INTEGER   NOT NULL,
    scheduled_for DATE      NULL,
    UNIQUE (column_id, position) DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX board_cards_board_scheduled_idx ON board_cards (board_id, scheduled_for);

-- Existing repos get a board with the default columns, and their issues get
-- cards: open issues in Future, closed issues in Done.
INSERT INTO boards (repo_id) SELECT id FROM repos;

INSERT INTO board_columns (board_id, name, position)
    SELECT b.id, v.name, v.pos
    FROM boards b
    CROSS JOIN (VALUES ('Scheduled', 0), ('Future', 1), ('Now', 2),
                       ('In progress', 3), ('Done', 4)) AS v(name, pos);

INSERT INTO board_cards (board_id, column_id, issue_id, position)
    SELECT b.id, c.id, i.id,
           ROW_NUMBER() OVER (PARTITION BY c.id ORDER BY i.number)
    FROM issues i
    JOIN boards b ON b.repo_id = i.repo_id
    JOIN board_columns c ON c.board_id = b.id
        AND c.name = CASE WHEN i.state = 'closed' THEN 'Done' ELSE 'Future' END;

-- +goose Down
DROP TABLE board_cards;
DROP TABLE board_columns;
DROP TABLE boards;
