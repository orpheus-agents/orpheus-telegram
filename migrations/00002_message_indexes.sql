-- +goose Up
CREATE INDEX messages_triggers ON messages (dialog_id, seq, part)
    WHERE is_trigger AND NOT excluded;
CREATE INDEX messages_pending ON messages (dialog_id, seq)
    WHERE clarification IS NOT NULL;
CREATE INDEX messages_albums ON messages (dialog_id, media_group_id, seq, part)
    WHERE media_group_id IS NOT NULL;
CREATE INDEX messages_ready ON messages (dialog_id, ready_at, seq)
    WHERE ready_at IS NOT NULL AND NOT excluded;

-- +goose Down
DROP INDEX messages_ready;
DROP INDEX messages_albums;
DROP INDEX messages_pending;
DROP INDEX messages_triggers;
