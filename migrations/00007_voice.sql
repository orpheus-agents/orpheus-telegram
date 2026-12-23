-- +goose Up
ALTER TABLE messages
    ADD COLUMN pending_voice jsonb,
    ADD COLUMN voice_seconds integer NOT NULL DEFAULT 0 CHECK (voice_seconds >= 0);
CREATE INDEX messages_voice ON messages (dialog_id, seq)
    WHERE pending_voice IS NOT NULL;

-- +goose Down
DROP INDEX messages_voice;
ALTER TABLE messages DROP COLUMN voice_seconds, DROP COLUMN pending_voice;
