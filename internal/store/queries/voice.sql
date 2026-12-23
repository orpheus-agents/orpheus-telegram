-- name: FirstVoice :one
SELECT * FROM messages WHERE dialog_id = $1 AND pending_voice IS NOT NULL
ORDER BY seq LIMIT 1;

-- name: FinishVoice :execrows
UPDATE messages SET pending_voice = NULL, body = $4, is_trigger = $5,
    voice_seconds = $6, reply_context = $7, excluded = $8
WHERE dialog_id = $1 AND seq = $2 AND pending_voice = $3 AND NOT excluded;

-- name: VoiceText :one
SELECT body FROM messages m WHERE m.dialog_id=$1 AND m.telegram_message_id=$2
 AND voice_seconds>0 AND NOT excluded
UNION ALL
SELECT (reply_context->>'text')::text FROM messages r WHERE r.dialog_id=$1 AND r.reply_to=$2
 AND reply_context->>'media'='voice' AND reply_context->>'text' IS NOT NULL AND NOT excluded
LIMIT 1;
