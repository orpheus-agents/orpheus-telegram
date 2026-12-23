# Telegram Bot API client

Use `NewClient` with the bot token and the process-wide proxy URL. The
client accepts HTTP, HTTPS and SOCKS5 proxies. It does not follow redirects
or expose raw request URLs and Telegram error descriptions to callers.

Call `Me` to obtain the bot ID and username. For each bot, run one long
poll at a time. `Poll` returns the page and a candidate cursor together.
Commit the cursor with all database changes for that page before polling
again. On rollback, reuse the previous cursor.

`Send` attempts a single plain text or Rich Markdown message. The caller
owns scheduling, retries and fallback to plain text. Check the sanitized
API error for a rate limit or a confirmed formatting problem. A network
error leaves the delivery outcome unknown.

## Outbound scheduling

Commands and queued deliveries share a single send slot per bot, chat
and topic. A blocked send leaves other dialogs and long polling free.
The scheduler scans past busy dialogs when a page fills up.

Each accepted command queues its localized reply in the PostgreSQL
transaction that commits its effects and the update cursor. Even public
`/id` replies survive restarts without creating a dialog. Each bot keeps
at most 128 pending replies per address across 128 addresses. At capacity,
the connector logs a warning and drops excess replies without blocking
the command or polling.

Replies wait behind the oldest pending reply to the same address.
On restart the sender rechecks access for restricted commands, discards
replies for removed bots and respects stored retry delays. It records
each attempt before sending, up to three attempts in total. Temporary
errors use backoff and respect `retry_after`. If Telegram accepted a reply
but the receipt was lost, retrying may duplicate the reply. The effect of
the command is committed only once. Group migration clears old replies.

## Polling conflicts

Both `validate` and `serve` check each workflow's optional `telegram.bot_id`
against `getMe` and call `getWebhookInfo` once per bot before recovery.
Remove any active webhook before switching to polling. The connector
never changes it. A 401 or 403 during polling stops the process.
The connector retries a 409 on the first poll once to allow a previous
poll to finish. Any later 409 stops the process.
Check the token, webhook and other pollers before restarting.

## Receipts and commentary

A successful send must return the intended chat and topic. A mismatch
ends delivery immediately, even for Rich Markdown. Retrying could send
another copy to the wrong destination.

Progress messages are silent. A final answer, stop or terminal run event
discards queued comments, including retries. Telegram can still complete
a request that was already in flight. Published comments stay in the chat.

Optional voice transcripts run independently of answer delivery. Each
silent part needs the current dialog generation and the original message.
A reset cancels outstanding sends. A failed part stops that transcript
without a retry. Telegram may have already accepted an in-flight part.

Group answers reply to the first trigger in the batch. The first part
keeps its reply target across retries and plain text fallback. Telegram
may send in the same topic if the original was deleted. Private answers
and commentary use ordinary sends. Optional start reactions are best
effort and never delay agent work.
