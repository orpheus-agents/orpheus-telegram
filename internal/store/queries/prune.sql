-- name: ProtectedPosition :one
SELECT seq FROM messages WHERE dialog_id = $1
 AND ((seq > sqlc.arg(processed_through) AND is_trigger AND NOT excluded)
      OR ready_at > $2 OR clarification IS NOT NULL)
 ORDER BY seq LIMIT 1;

-- name: History :many
SELECT * FROM messages WHERE dialog_id = $1 AND seq <= sqlc.arg(through)
ORDER BY seq DESC, part DESC LIMIT 256;
