-- name: RecoveryPage :many
SELECT id, bot_id, chat_id, topic_id, workflow, last_seq, next_action_at,
       (pending_operation IS NOT NULL)::boolean AS submitting,
       (pending_cancel IS NOT NULL)::boolean AS cancelling,
       (session_state IS NOT NULL)::boolean AS has_session,
       COALESCE(session_state #>> '{Latest,Status}', '')::text AS status
FROM dialogs WHERE id > sqlc.arg(after_id) ORDER BY id LIMIT 256;

-- name: Ready :many
SELECT id, bot_id FROM dialogs WHERE next_action_at <= now()
ORDER BY next_action_at, id LIMIT 64;

-- name: WakeDialog :exec
UPDATE dialogs SET next_action_at = now() WHERE id = $1;
