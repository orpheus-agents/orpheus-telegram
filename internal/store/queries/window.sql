-- name: TriggerPage :many
SELECT * FROM messages WHERE dialog_id=$1 AND seq>sqlc.arg(processed_through)
 AND is_trigger AND NOT excluded ORDER BY seq, part LIMIT 256;

-- name: InputWindow :many
SELECT * FROM messages WHERE dialog_id=$1 AND seq>sqlc.arg(processed_through)
 AND seq<=sqlc.arg(through) AND NOT outgoing
ORDER BY seq DESC, part DESC LIMIT 256;

-- name: UnfinishedAlbum :one
SELECT ready_at FROM messages WHERE dialog_id=$1 AND seq>sqlc.arg(processed_through)
 AND seq<=sqlc.arg(through) AND ready_at>now()
ORDER BY ready_at DESC LIMIT 1;
