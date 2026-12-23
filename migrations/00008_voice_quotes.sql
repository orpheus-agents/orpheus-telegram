-- +goose Up
CREATE INDEX messages_voice_quotes ON messages (dialog_id, reply_to)
    WHERE reply_context->>'media' = 'voice'
      AND reply_context->>'text' IS NOT NULL AND NOT excluded;

-- +goose Down
DROP INDEX messages_voice_quotes;
