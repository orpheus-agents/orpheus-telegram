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
