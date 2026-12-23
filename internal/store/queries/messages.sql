-- name: InsertMessage :execrows
INSERT INTO messages (dialog_id, seq, part, telegram_message_id, sent_at, author_id,
    author_name, is_bot, outgoing, body, reply_to, forward_origin, attachments,
    media_group_id, is_trigger, tags, ready_at, reply_context, pending_voice)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, jsonb_set(sqlc.narg(pending_voice)::jsonb, '{revision}', to_jsonb(gen_random_uuid())))
ON CONFLICT (dialog_id, telegram_message_id) DO NOTHING;

-- name: MessageByTelegramID :one
SELECT * FROM messages WHERE dialog_id = $1 AND telegram_message_id = $2;

-- name: EditMessage :execrows
UPDATE messages SET body = $3, attachments = $4, is_trigger = $5, tags = $6, ready_at = $7, reply_context = $8, reply_to = $9, pending_voice = jsonb_set(sqlc.narg(pending_voice)::jsonb, '{revision}', to_jsonb(gen_random_uuid())), voice_seconds = 0
WHERE dialog_id = $1 AND telegram_message_id = $2 AND seq > sqlc.arg(frozen_through)
  AND NOT outgoing AND NOT excluded;

-- name: RecentMessages :many
SELECT * FROM messages WHERE dialog_id = $1 AND seq <= sqlc.arg(through) AND NOT excluded
ORDER BY seq DESC, part DESC LIMIT 256;

-- name: NewMessages :many
SELECT * FROM messages WHERE dialog_id = $1 AND seq > sqlc.arg(processed_through)
  AND seq <= sqlc.arg(through) AND NOT outgoing AND NOT excluded ORDER BY seq, part;

-- name: TrimMessages :execrows
DELETE FROM messages WHERE ctid IN (
    SELECT old.ctid FROM messages AS old WHERE old.dialog_id = $1 AND old.seq <= sqlc.arg(through)
    ORDER BY seq, part LIMIT 256
);

-- name: ClearMessages :exec
DELETE FROM messages WHERE dialog_id = $1;
