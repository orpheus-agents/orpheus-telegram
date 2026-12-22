# Telegram input hook

Register a direct Orpheus service for the same bot as the connector.
Set `TELEGRAM_BOT_API_URL` to `https://api.telegram.org` and provide
`TELEGRAM_BOT_TOKEN` as a secret. Set `TELEGRAM_PROXY_URL` on this service
if the sandbox needs an HTTP proxy. The sandbox needs Python 3.

The hook checks the bot ID even on text-only runs. The request manifest
contains file references and limits. It contains no credentials.
The hook enforces the declared and downloaded sizes, including the total
batch budget. It rejects redirects.

Each attachment has a result in
`.orpheus/telegram/<batch>/<message_id>.json` under the workspace.
Read its `path` for the local file or `skipped` for the reason it is
unavailable. The original filename is metadata. Never use it as a path.
