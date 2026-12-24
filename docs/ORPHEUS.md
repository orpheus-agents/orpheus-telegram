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
Credentials stay outside the operation. The run's service list supplies
the file service to the hook. The sandbox receives only the services
[explicitly listed for the agent](WORKFLOWS.md#bot-access).
Pass the file manifest without secrets, even for text-only requests.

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

## Messages for the agent

Each Telegram message in a new run is a Markdown document. YAML front
matter identifies the sender and the role of the message. The body keeps
the text or caption, including line breaks. A file can have an empty body.

```markdown
---
role: request
id: 42
author: Alice
sender_id: 17
reply_to: 41
---
Please check **the report**.
```

Only `request` asks the agent to act. Treat `discussion`, `previous_request`
and `previous_agent_answer` as context. The optional `reply_context` and
`forwarded_from` describe quoted and forwarded material. The sender of
the current message determines access. The `album` field groups related
media. The `file` field points to the [attachment result](SANDBOX.md).

A single clarification uses the same format. When a clarification includes
several messages, Orpheus must deliver the entire group together. The
connector sends one document with a YAML `messages` list of headers and
one numbered Markdown section per list item, in order. Each section quotes
the corresponding text. A single receipt covers the whole clarification.
