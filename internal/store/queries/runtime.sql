-- name: RecoveryPage :many
SELECT id, bot_id, chat_id, topic_id, workflow, last_seq, next_action_at,
       (pending_operation IS NOT NULL)::boolean AS submitting,
       (pending_cancel IS NOT NULL)::boolean AS cancelling,
       (session_state IS NOT NULL)::boolean AS has_session,
       COALESCE(session_state #>> '{Latest,Status}', '')::text AS status
FROM dialogs WHERE id > sqlc.arg(after_id) ORDER BY id LIMIT 256;

-- name: Ready :many
SELECT id, bot_id, chat_id, topic_id, generation, workflow, event_cursor,
       CASE WHEN pending_operation IS NULL AND pending_cancel IS NULL
            THEN session_state END::jsonb AS watch_state
FROM dialogs WHERE next_action_at <= now()
ORDER BY next_action_at, id LIMIT 64;

-- name: WakeDialog :exec
UPDATE dialogs SET next_action_at = now() WHERE id = $1;

-- name: DueSends :many
SELECT sqlc.embed(p), d.chat_id, d.topic_id
FROM deliveries p
JOIN dialogs d ON d.id = p.dialog_id AND d.generation = p.generation
WHERE p.retry_at <= now() AND p.dialog_id <> ALL(sqlc.arg(skipped)::bigint[])
ORDER BY p.retry_at LIMIT 64;

-- name: QueueStats :one
SELECT (SELECT count(*) FROM messages WHERE pending_voice IS NOT NULL) AS voices, count(*) AS waiting,
       COALESCE(extract(epoch FROM min(m.sent_at)), 0)::double precision AS oldest
FROM messages m JOIN dialogs d ON d.id = m.dialog_id
WHERE m.is_trigger AND NOT m.excluded AND m.seq > d.processed_through;
