-- name: QueueReply :execrows
-- LockCursor serializes producers for this bot. Keep public /id bounded.
INSERT INTO command_replies (bot_id, chat_id, topic_id, workflow, sender_id, sender_bot, body)
SELECT $1, $2, $3, $4, $5, $6, $7
WHERE (SELECT count(*) FROM command_replies WHERE bot_id = $1 AND chat_id = $2 AND topic_id = $3) < 128
  AND (EXISTS (SELECT 1 FROM command_replies WHERE bot_id = $1 AND chat_id = $2 AND topic_id = $3)
       OR NOT EXISTS (SELECT 1 FROM command_replies WHERE bot_id = $1 GROUP BY chat_id, topic_id OFFSET 127));

-- name: ReplyHeads :many
-- A delayed head blocks subsequent replies to the same address.
SELECT DISTINCT ON (bot_id, chat_id, topic_id) id, bot_id, chat_id, topic_id,
       workflow, sender_id, sender_bot, attempts, retry_at <= now() AS due
FROM command_replies
ORDER BY bot_id, chat_id, topic_id, id;

-- name: AttemptReply :one
UPDATE command_replies SET attempts = attempts + 1, retry_at = now() + interval '1 minute'
WHERE id = $1 AND attempts = $2 AND attempts < 3 AND retry_at <= now()
RETURNING body;

-- name: DelayReply :exec
UPDATE command_replies SET retry_at = now() + sqlc.arg(delay_seconds)::bigint * interval '1 second'
WHERE id = $1 AND attempts = $2;

-- name: DeleteReply :exec
DELETE FROM command_replies WHERE id = $1 AND attempts = $2;

-- name: ClearReplies :exec
DELETE FROM command_replies WHERE bot_id = $1 AND chat_id = $2;

-- name: DiscardOrphanReplies :exec
DELETE FROM command_replies WHERE bot_id <> ALL(sqlc.arg(bot_ids)::bigint[]);
