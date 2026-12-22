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

## Files sent during a run

Set `AGENTBOX_API_KEY` on the connector to import a clarification into
a running sandbox. Use `AGENTBOX_API_URL` for a custom endpoint. Without
the key, file requests wait for the next run. Text needs no AgentBox key.

The connector checks that the run and sandbox are still active and
starts the Python hook in `import` mode. It passes the manifest in
`ORPHEUS_TELEGRAM_REQUEST` and streams files in manifest order over
stdin. Each frame starts with a signed 64-bit big-endian length. A negative
value marks a skipped file. Otherwise the payload follows immediately.

The batch deadline covers inspection through completion. Cancellation
interrupts the transfer. Only a successful exit and a final active-run
check allow the connector to submit the clarification. A retry uses
the same batch and replaces its results.
