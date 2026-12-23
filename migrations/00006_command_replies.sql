-- +goose Up
-- Public /id has no dialog. Keep only pending replies, in acceptance order.
CREATE TABLE command_replies (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    bot_id bigint NOT NULL REFERENCES bots,
    chat_id bigint NOT NULL CHECK (chat_id <> 0),
    topic_id bigint NOT NULL CHECK (topic_id >= 0),
    workflow text NOT NULL,
    sender_id bigint NOT NULL,
    sender_bot boolean NOT NULL,
    body text NOT NULL,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 3),
    retry_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX command_replies_address ON command_replies (bot_id, chat_id, topic_id, id);

-- +goose Down
DROP TABLE command_replies;
