-- name: StagePart :execrows
INSERT INTO deliveries (bot_id, dialog_id, generation, kind, source_id, part, body, rich, is_final, retry_at, reply_to, run_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING;

-- name: DueParts :many
SELECT p.* FROM deliveries p
JOIN dialogs d ON d.id = p.dialog_id AND d.generation = p.generation
WHERE p.retry_at <= now() ORDER BY p.retry_at LIMIT $1;

-- name: LockPart :one
SELECT * FROM deliveries WHERE bot_id = $1 AND kind = $2 AND source_id = $3 AND part = $4 FOR UPDATE;

-- name: AttemptPart :exec
UPDATE deliveries SET attempts = attempts + 1, retry_at = $5
WHERE bot_id = $1 AND kind = $2 AND source_id = $3 AND part = $4;

-- name: FinishPart :exec
UPDATE deliveries SET retry_at = $5, telegram_message_id = $6, failed = $7, rich = $8
WHERE bot_id = $1 AND kind = $2 AND source_id = $3 AND part = $4;

-- name: ActivatePart :exec
UPDATE deliveries SET retry_at = now()
WHERE bot_id = $1 AND kind = $2 AND source_id = $3 AND part = $4
 AND retry_at IS NULL AND telegram_message_id IS NULL AND NOT failed;


-- name: AdvanceOutput :exec
UPDATE dialogs SET last_seq = last_seq + 1 WHERE id = $1;

-- name: DiscardProgress :exec
DELETE FROM deliveries WHERE dialog_id = $1 AND generation = $2
 AND kind = 'message' AND NOT is_final AND telegram_message_id IS NULL AND NOT failed;

-- name: DiscardStaleProgress :exec
-- Old versions could commit a terminal event without retiring progress.
-- Recovery runs before any poller or sender starts.
DELETE FROM deliveries p USING dialogs d
WHERE p.dialog_id = d.id AND p.generation = d.generation
  AND p.kind = 'message' AND NOT p.is_final AND p.telegram_message_id IS NULL AND NOT p.failed
  AND (d.pending_cancel IS NOT NULL OR d.session_state ->> 'Answered' = 'true'
       OR COALESCE(d.session_state #>> '{Latest,Status}', '') IN ('', 'completed', 'failed', 'cancelled'));
