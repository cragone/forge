-- +goose Up
-- The Done column is marked by a flag instead of its name, so it can be
-- renamed. Moving a card into a done column closes its issue; moving it out
-- reopens it. A board has at most one done column.
ALTER TABLE board_columns ADD COLUMN is_done BOOLEAN NOT NULL DEFAULT false;
UPDATE board_columns SET is_done = true WHERE name = 'Done';
CREATE UNIQUE INDEX board_columns_one_done_idx ON board_columns (board_id) WHERE is_done;

-- +goose Down
DROP INDEX board_columns_one_done_idx;
ALTER TABLE board_columns DROP COLUMN is_done;
