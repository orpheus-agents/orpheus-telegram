-- name: FirstVoice :one
SELECT * FROM messages WHERE dialog_id = $1 AND pending_voice IS NOT NULL
ORDER BY seq LIMIT 1;

-- name: FinishVoice :execrows
UPDATE messages SET pending_voice = NULL, body = $4, is_trigger = $5,
    voice_seconds = $6, reply_context = $7, excluded = $8
WHERE dialog_id = $1 AND seq = $2 AND pending_voice = $3 AND NOT excluded;
