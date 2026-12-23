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

Command effects commit before replying. Replies are best effort and stay
in memory, including public `/id` responses. The queue holds up to 128
replies per destination across 128 waiting destinations. Excess replies
are dropped with a warning. A confirmed 429 waits for at least
`retry_after`, with three attempts in total. Restarting loses unsent
command replies. Agent answers use the durable PostgreSQL queue.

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

Group answers reply to the first trigger in the batch. The first part
keeps its reply target across retries and plain text fallback. Telegram
may send in the same topic if the original was deleted. Private answers
and commentary use ordinary sends. Optional start reactions are best
effort and never delay agent work.
