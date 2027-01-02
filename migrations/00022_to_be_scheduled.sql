-- +goose Up
-- The first default column is now "To be scheduled". Boards that already have
-- a column of that name keep both as they are, since names are unique.
UPDATE board_columns c SET name = 'To be scheduled'
    WHERE c.name = 'Scheduled' AND NOT EXISTS (
        SELECT 1 FROM board_columns o WHERE o.board_id = c.board_id AND o.name = 'To be scheduled');

-- +goose Down
UPDATE board_columns c SET name = 'Scheduled'
    WHERE c.name = 'To be scheduled' AND NOT EXISTS (
        SELECT 1 FROM board_columns o WHERE o.board_id = c.board_id AND o.name = 'Scheduled');
