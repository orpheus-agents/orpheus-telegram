-- name: ProtectedPosition :one
SELECT seq FROM messages WHERE dialog_id = $1
 AND ((seq > sqlc.arg(processed_through) AND is_trigger) OR ready_at > $2 OR clarification IS NOT NULL)
 AND NOT excluded ORDER BY seq LIMIT 1;
