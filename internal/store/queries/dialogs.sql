-- name: EnsureBot :exec
INSERT INTO bots (bot_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: BotCursor :one
SELECT * FROM bots WHERE bot_id = $1;

-- name: SaveCursor :exec
UPDATE bots SET next_offset = $2, last_update_at = $3 WHERE bot_id = $1;

-- name: EnsureDialog :exec
INSERT INTO dialogs (bot_id, chat_id, topic_id, workflow)
VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING;

-- name: LockDialog :one
SELECT * FROM dialogs WHERE bot_id = $1 AND chat_id = $2 AND topic_id = $3 AND workflow = $4
FOR UPDATE;

-- name: LockDialogByID :one
SELECT * FROM dialogs WHERE id = $1 FOR UPDATE;

-- name: LockGroup :many
SELECT * FROM dialogs WHERE bot_id = $1 AND chat_id = $2 ORDER BY id FOR UPDATE;

-- name: SaveDialog :exec
UPDATE dialogs SET generation = $2, last_seq = $3, processed_through = $4,
    session_state = $5, event_cursor = $6, pending_operation = $7,
    pending_cancel = $8, next_action_at = $9 WHERE id = $1;

-- name: DueDialogs :many
SELECT id FROM dialogs WHERE next_action_at <= now()
ORDER BY next_action_at, id LIMIT $1;
