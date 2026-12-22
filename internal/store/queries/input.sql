-- name: AlbumTail :one
SELECT seq, part FROM messages WHERE dialog_id = $1 AND seq > sqlc.arg(frozen_through)
 AND media_group_id = $2 AND NOT excluded
ORDER BY seq DESC, part DESC LIMIT 1;

