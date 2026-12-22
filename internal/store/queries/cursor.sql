-- name: LockCursor :one
SELECT next_offset, last_update_at, ARRAY(
    SELECT g.chat_id FROM retired_groups g
    WHERE g.bot_id = b.bot_id AND g.chat_id = ANY(sqlc.arg(page_chats)::bigint[])
)::bigint[] AS retired
FROM bots b WHERE b.bot_id = $1 FOR UPDATE;

-- name: RetireGroup :execrows
INSERT INTO retired_groups (bot_id, chat_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;
