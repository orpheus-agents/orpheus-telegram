-- +goose Up
CREATE TABLE retired_groups (
    bot_id bigint NOT NULL REFERENCES bots(bot_id),
    chat_id bigint NOT NULL CHECK (chat_id < 0),
    PRIMARY KEY (bot_id, chat_id)
);
ALTER TABLE deliveries ADD COLUMN run_id uuid;

-- +goose Down
ALTER TABLE deliveries DROP COLUMN run_id;
DROP TABLE retired_groups;
