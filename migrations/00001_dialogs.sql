-- +goose Up
CREATE TABLE bots (
    bot_id bigint PRIMARY KEY CHECK (bot_id > 0),
    next_offset bigint,
    last_update_at timestamptz,
    CHECK ((next_offset IS NULL) = (last_update_at IS NULL))
);

CREATE TABLE dialogs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    bot_id bigint NOT NULL REFERENCES bots,
    chat_id bigint NOT NULL CHECK (chat_id <> 0),
    topic_id bigint NOT NULL DEFAULT 0 CHECK (topic_id >= 0),
    workflow text NOT NULL CHECK (workflow <> ''),
    generation bigint NOT NULL DEFAULT 1 CHECK (generation > 0),
    last_seq bigint NOT NULL DEFAULT 0,
    processed_through bigint NOT NULL DEFAULT 0 CHECK (processed_through BETWEEN 0 AND last_seq),
    session_state jsonb,
    event_cursor text,
    pending_operation jsonb,
    pending_cancel jsonb,
    next_action_at timestamptz,
    UNIQUE (bot_id, chat_id, topic_id, workflow),
    UNIQUE (bot_id, id)
);

CREATE INDEX dialogs_due ON dialogs (next_action_at, id) WHERE next_action_at IS NOT NULL;

CREATE TABLE messages (
    dialog_id bigint NOT NULL REFERENCES dialogs ON DELETE CASCADE,
    seq bigint NOT NULL CHECK (seq > 0),
    part integer NOT NULL DEFAULT 1 CHECK (part > 0),
    telegram_message_id bigint NOT NULL CHECK (telegram_message_id > 0),
    sent_at timestamptz NOT NULL,
    author_id bigint,
    author_name text NOT NULL DEFAULT '',
    is_bot boolean NOT NULL DEFAULT false,
    outgoing boolean NOT NULL DEFAULT false,
    body text NOT NULL,
    reply_to bigint,
    forward_origin jsonb,
    attachments jsonb,
    media_group_id text,
    is_trigger boolean NOT NULL DEFAULT false,
    tags text[] NOT NULL DEFAULT '{}',
    ready_at timestamptz,
    excluded boolean NOT NULL DEFAULT false,
    clarification jsonb,
    PRIMARY KEY (dialog_id, seq, part),
    UNIQUE (dialog_id, telegram_message_id),
    CHECK (part = 1 OR media_group_id IS NOT NULL),
    CHECK (NOT (outgoing AND is_trigger))
);

CREATE TABLE deliveries (
    bot_id bigint NOT NULL,
    dialog_id bigint NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    kind text NOT NULL CHECK (kind IN ('message', 'run_status', 'rejection')),
    source_id uuid NOT NULL,
    part integer NOT NULL CHECK (part > 0),
    body text NOT NULL,
    rich boolean NOT NULL,
    is_final boolean NOT NULL,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    retry_at timestamptz,
    telegram_message_id bigint CHECK (telegram_message_id > 0),
    failed boolean NOT NULL DEFAULT false,
    PRIMARY KEY (bot_id, kind, source_id, part),
    FOREIGN KEY (bot_id, dialog_id) REFERENCES dialogs (bot_id, id) ON DELETE CASCADE,
    CHECK (NOT (failed AND telegram_message_id IS NOT NULL)),
    CHECK (retry_at IS NULL OR (NOT failed AND telegram_message_id IS NULL))
);

CREATE INDEX deliveries_due ON deliveries (retry_at) WHERE retry_at IS NOT NULL;
CREATE INDEX deliveries_dialog ON deliveries (dialog_id, generation);

-- +goose Down
DROP TABLE deliveries;
DROP TABLE messages;
DROP TABLE dialogs;
DROP TABLE bots;
