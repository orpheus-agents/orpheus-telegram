-- name: ProtectedPosition :one
SELECT seq FROM (
    (SELECT m.seq FROM messages m WHERE m.dialog_id = $1 AND m.seq > sqlc.arg(processed_through)
     AND m.is_trigger AND NOT excluded ORDER BY seq LIMIT 1)
    UNION ALL
    (SELECT m.seq FROM messages m WHERE m.dialog_id = $1 AND m.pending_voice IS NOT NULL ORDER BY seq LIMIT 1)
    UNION ALL
    (SELECT m.seq FROM messages m WHERE m.dialog_id = $1 AND m.clarification IS NOT NULL ORDER BY seq LIMIT 1)
    UNION ALL
    (SELECT m.seq FROM messages m WHERE m.dialog_id = $1 AND m.ready_at > $2 ORDER BY seq LIMIT 1)
) protected ORDER BY seq LIMIT 1;

-- name: History :many
SELECT * FROM messages WHERE dialog_id = $1 AND seq <= sqlc.arg(through)
ORDER BY seq DESC, part DESC LIMIT 256;
