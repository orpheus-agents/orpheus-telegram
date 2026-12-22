-- +goose Up
ALTER TABLE messages ADD COLUMN reply_context jsonb;

-- +goose Down
ALTER TABLE messages DROP COLUMN reply_context;
