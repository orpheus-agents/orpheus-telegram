-- name: RetireDeliveries :exec
DELETE FROM deliveries AS part
WHERE part.dialog_id = $1 AND part.generation = $2
AND (part.kind = 'rejection' OR sqlc.arg(rollover)::boolean)
AND NOT EXISTS (
    SELECT 1 FROM deliveries AS pending
    WHERE pending.bot_id = part.bot_id AND pending.kind = part.kind
      AND pending.source_id = part.source_id AND pending.retry_at IS NOT NULL
)
AND EXISTS (
    SELECT 1 FROM deliveries AS done
    WHERE done.bot_id = part.bot_id AND done.kind = part.kind
      AND done.source_id = part.source_id AND (done.failed OR done.telegram_message_id IS NOT NULL)
);
