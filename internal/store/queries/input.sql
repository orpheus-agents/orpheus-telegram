-- name: AlbumTail :one
SELECT m.seq, m.part, NOT EXISTS (
    SELECT 1 FROM messages v WHERE v.dialog_id = m.dialog_id AND v.seq = m.seq AND NOT v.excluded
) AS withdrawn
FROM messages m WHERE m.dialog_id = $1 AND m.seq > sqlc.arg(frozen_through)
 AND m.media_group_id = $2
ORDER BY m.seq DESC, m.part DESC LIMIT 1;
