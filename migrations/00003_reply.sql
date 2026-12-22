-- +goose Up
ALTER TABLE deliveries ADD COLUMN reply_to bigint CHECK (reply_to > 0);

-- +goose Down
ALTER TABLE deliveries DROP COLUMN reply_to;
