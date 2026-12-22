-- name: ExcludeRequests :exec
UPDATE messages AS m SET excluded = true, is_trigger = false
WHERE m.dialog_id = $1 AND m.seq IN (
  SELECT t.seq FROM messages t WHERE t.dialog_id = $1
    AND t.seq BETWEEN sqlc.arg(first_seq) AND sqlc.arg(last_seq) AND t.is_trigger
);

-- name: SetClarification :exec
UPDATE messages SET clarification = $3 WHERE dialog_id = $1 AND seq = $2 AND part = 1;

-- name: PendingClarifications :many
SELECT seq, clarification FROM messages
WHERE dialog_id = $1 AND clarification IS NOT NULL ORDER BY seq;
