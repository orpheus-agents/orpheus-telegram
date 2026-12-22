# Orpheus requests

`internal/orpheus.Prepare` produces an operation to persist before
submission. It assigns a UUID once. Keep its exact request body and
destination for retries.

| Destination | Operation | Lookup key |
| --- | --- | --- |
| New session | Create session with multiple runs enabled | Input fingerprint |
| Existing session | Create run | Input fingerprint |
| Running agent | Send one clarification | External message key |

The UUID supplies the lookup key and the `Idempotency-Key` header.
Credentials stay outside the operation. Only the hook receives the file
service through the run's service list. Pass the file manifest without
secrets, even if the request contains only text.

`Submit` makes one POST. A missing or malformed acceptance is an unknown
outcome. Retry only while the original request is still valid. Cancellation
uses the original session and run IDs.

Use HTTPS for remote endpoints. As in the Mattermost connector,
`ORPHEUS_BASE_URL` also accepts explicit HTTP for deployments on a
trusted private network. HTTP exposes the token and request content to
anyone able to read traffic on that network.

Verify an unresolved clarification with the session ID that accepted it,
the original run ID and the external message key. The current session can
change while a receipt is outstanding. A confirmed missing session or run
releases the binding without replaying the input. Transient errors keep
the same lookup address for retry.
