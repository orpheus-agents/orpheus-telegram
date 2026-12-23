-- name: CurrentSubmission :one
SELECT EXISTS (SELECT 1 FROM dialogs WHERE id=$1 AND generation=$2
 AND pending_operation #>> '{Operation,Key}' = sqlc.arg(operation_key)::text);

-- name: CurrentGeneration :one
SELECT EXISTS (SELECT 1 FROM dialogs WHERE id=$1 AND generation=$2);
