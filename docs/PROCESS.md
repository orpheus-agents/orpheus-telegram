# Process settings

Export variables before starting the process. Keep secrets outside workflow
files. The connector needs these settings for every deployment.

| Required variable | Value |
| --- | --- |
| `DATABASE_URL` | PostgreSQL connection string for the connector's dedicated database |
| `ORPHEUS_BASE_URL` | Orpheus endpoint. Use HTTPS outside trusted networks |
| `ORPHEUS_API_KEY` | Bearer token for the Orpheus API |
| `ORPHEUS_CATALOG_TIMEOUT` | Deadline per workflow catalog pass. Defaults to `30s`, minimum `1s`. Each HTTP request still has a 30-second limit |

Set each bot token in the variable named by its workflow's
`telegram.token_env`. The connector calls `getMe` once per distinct token,
then checks for [routing conflicts](ROUTING.md) across each bot's workflows.

| Optional variable | Default and behavior |
| --- | --- |
| `WORKFLOWS_DIR` | `workflows`. Directory containing [Markdown workflows](WORKFLOWS.md) |
| `MAX_REQUEST_BYTES` | 1,048,576 bytes per Orpheus request. Accepts 16,384 through 1,048,576 inclusive. The hook and workflow instructions must fit a minimal session request |
| `TELEGRAM_PROXY_URL` | No explicit proxy. Set an HTTP, HTTPS or SOCKS5 proxy for all bots |
| `TELEGRAM_LANGUAGE` | [Connector messages](LANGUAGE.md) in English (`en`) or Russian (`ru`). Defaults to `en` |
| `AGENTBOX_API_KEY`, `AGENTBOX_API_URL` | Optional [file import during a run](SANDBOX.md#files-sent-during-a-run) and SDK endpoint. Without a key, file requests wait for the next run |

## Transcription

Both validation and startup require `TRANSCRIPTION_API_KEY` if any
[workflow](WORKFLOWS.md#voice-messages) enables voice processing. The app
uses `TRANSCRIPTION_MODEL` (default `gpt-transcribe`) and
`TRANSCRIPTION_BASE_URL` (default `https://api.openai.com/v1`).
`TRANSCRIPTION_PROXY_URL` sets a separate HTTP, HTTPS or SOCKS5 proxy.
Keep these settings in the connector process.

## Database ownership

Use one database per connector and connect directly to PostgreSQL or use
session pooling. Transaction pooling cannot hold the session lock. Budget
one extra connection outside the application pool.

Before recovering dialogs, the process takes a database-wide advisory lock.
A replacement waits for the previous process to exit, retrying every second.
While waiting, health returns 200 and readiness returns 503. The owner checks
its connection every second with a two-second timeout. A failed check cancels
the workers and stops the process. During normal shutdown the process holds
the lock until workers finish saving delivery receipts.

After acquiring the lock, the new process waits nine seconds and checks the
connection before recovery. This gives a previous owner time to detect a
lost session and save receipts. A longer OS pause or network outage can
still allow overlapping work. The lock cannot protect two deployments using
the same token with different databases. Stop any older version without a
lock before starting the first protected instance.

The poller allows five seconds to read the cursor and thirty seconds to
commit a page, including waiting for a pool connection. The Telegram long
poll runs separately. After a database error, the poller reloads the committed
cursor before requesting updates again.

## Logs and group migration

Logs are JSON on stderr. In a routed group, an explicit mention, name
or reply to the bot from a human outside the allowlist produces an
INFO routing decision with `reason=user_not_allowed` and `user_id`.
The request starts no run and gets no reply. Supported messages remain
discussion context. For unsupported media, only the caption can supply text.
Set `LOG_LEVEL=debug` to see ordinary discussion and skipped messages.
Correlate updates, accepted runs and sends
by workflow, chat, topic, message and dialog IDs. Private chat identifiers
are pseudonymous and change on restart. Group IDs remain visible.

When Telegram reports a group upgrade, check the warning for
`old_chat_id` and `new_chat_id`. Update the workflow routes explicitly
and restart. Either migration event resets all dialogs under the old ID,
withdraws pending work and requests cancellation of active runs. The new
group inherits no access, history or replies. No webhook or extra poller
is required.

Routing decisions after route lookup, accepted runs and sends include
`bot_id`, `chat_id`, normalized `topic_id` and `workflow`. Match an incoming
`message_id` to the accepted trigger. Join accepted and finished runs and
their queued sends by `run_id`, even when a later run has started. A send's
`source_id` identifies the outbox item. Its `message_id` is the Telegram
receipt. Pre-upgrade rows and local notices without a run omit `run_id`.

## System endpoints

Keep `LISTEN_ADDR` (default `:8080`) private. The listener serves only probes
and metrics. Bind to a local IP and TCP port, or use `:port` for all interfaces.

| GET | Result |
| --- | --- |
| `/healthz`, `/health` | 200 while the server is running |
| `/readyz`, `/ready` | 503 during catalog checks, initialization and shutdown, 200 after recovery |
| `/metrics` | Prometheus metrics for Go, the process and the connector |

The image runs `orpheus-telegram healthcheck` against local readiness.
Probes make no dependency calls. Use a single replica with no overlap
between deployments. On SIGTERM, readiness fails immediately. HTTP
draining, delivery receipt commits and in-flight transcription requests
share a five-second shutdown window. Polling, Telegram downloads and new
provider attempts (including retries after a 429) stop immediately. Only
an already dispatched transcription request and its database write may
finish. If work stops before commit, the next owner resumes the recording.
A provider that received the first request may charge again. The lock
probe stays active during shutdown. Loss of ownership and dialog interrupts
cancel in-flight voice work immediately. Allow at least 10 seconds for both and process exit. Use
`docker run --stop-timeout 10` or `docker stop -t 10`. The smoke test
uses the same grace period. The CLI probes local addresses only and
tries both IPv4 and IPv6 loopback for the default wildcard listener.

Connector metrics use the prefix `orpheus_telegram_`.

- `last_poll_timestamp_seconds` records successful polls including empty
  responses. Match the numeric slot with the bot in startup logs.
- `pending_inputs`, `oldest_input_age_seconds` and `active_run_slots` are
  sampled every 15 seconds. Slots include pending admissions and cancellations.
  Check `queue_sample_timestamp_seconds` before using the last queue sample.
- `delivery_errors_total`, `delivery_retries_total` and `undeliverable_total`
  count failed sends, repeated attempts and retired parts of queued messages.

## Voice metrics

The `orpheus_telegram_` prefix also applies to these metrics.

- `voice_pending` counts waiting and active recordings. Check
  `queue_sample_timestamp_seconds` for freshness. Sampling runs every 15 seconds.
- `transcription_requests_total` counts HTTP attempts including retries.
- `voice_audio_seconds_total` adds the declared duration on the first HTTP
  attempt per job. It excludes local rejections and retries. The provider
  may still reject or fail to receive the request.
- `voice_processing_seconds` measures download and recognition by result.
  The labels contain no message content or Telegram identifiers.
