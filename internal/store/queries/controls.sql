-- name: WithdrawQueued :execrows
UPDATE messages AS m SET excluded = true, is_trigger = false, pending_voice = NULL
WHERE m.dialog_id = $1 AND m.seq > sqlc.arg(processed_through) AND NOT m.outgoing
 AND m.seq IN (SELECT t.seq FROM messages t WHERE t.dialog_id = $1 AND t.seq > sqlc.arg(processed_through) AND (t.is_trigger OR t.pending_voice IS NOT NULL));

-- name: ClearDeliveries :exec
DELETE FROM deliveries WHERE dialog_id = $1 AND generation = $2;
