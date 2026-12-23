-- name: TriggerPage :many
SELECT m.* FROM messages m WHERE m.dialog_id=$1 AND m.seq>sqlc.arg(processed_through)
 AND seq < COALESCE((SELECT v.seq FROM messages v WHERE v.dialog_id=$1
    AND v.pending_voice IS NOT NULL ORDER BY v.seq LIMIT 1), 9223372036854775807)
 AND is_trigger AND NOT excluded ORDER BY seq, part LIMIT 256;

-- name: InputWindow :many
SELECT * FROM messages WHERE dialog_id=$1 AND seq>sqlc.arg(processed_through)
 AND seq<=sqlc.arg(through) AND NOT outgoing
ORDER BY seq DESC, part DESC LIMIT 256;

-- name: UnfinishedAlbum :one
SELECT ready_at FROM messages WHERE dialog_id=$1 AND seq>sqlc.arg(processed_through)
 AND seq<=sqlc.arg(through) AND ready_at>now()
ORDER BY ready_at DESC LIMIT 1;
