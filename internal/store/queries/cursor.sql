-- name: LockCursor :one
SELECT * FROM bots WHERE bot_id = $1 FOR UPDATE;
