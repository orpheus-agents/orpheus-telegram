# Telegram input hook

Register a direct Orpheus service for the same bot as the connector.
Set `TELEGRAM_BOT_API_URL` to `https://api.telegram.org` and provide
`TELEGRAM_BOT_TOKEN` as a secret. Set `TELEGRAM_PROXY_URL` on this service
if the sandbox needs a proxy. The connector and the sandbox read separate
settings. The sandbox needs Python 3. Direct connections and HTTP proxies
use Python alone.

For `https://`, `socks5://` or `socks5h://` proxies, install curl through
the sandbox OS package manager in `/usr/bin` or `/bin`. For an HTTPS proxy,
check that `env PATH=/bin:/usr/bin curl --version` lists `HTTPS-proxy`.
The hook verifies the proxy certificate and the Telegram certificate separately. Use
`socks5h://` to resolve hostnames at the proxy.

The hook passes
the bot and proxy URLs to curl through stdin. It ignores user curl settings
and proxy bypass variables. If the proxy fails, the hook never retries
directly.

Check the `before_run` output in Orpheus if file preparation fails.
The hook reports the stage and a sanitized reason. For
example, `getMe (curl exit 7)` means the connection failed. Check whether
the sandbox can reach the proxy. For curl exit 35 (TLS handshake) or 60
(certificate verification), check both certificate chains and hostnames.
For `getMe (HTTP 401)`, check the bot token on the service. Never share credentials or full request URLs.

The service is required on every run. If the file list is empty, the hook
returns without reading bot credentials or contacting Telegram. The
connector still checks its own token at startup. For a nonempty file list,
including files from earlier discussion, the hook verifies the service bot
ID once before downloading. An invalid service token may only surface when
the first attachment arrives.

The request manifest contains file references and limits. It contains
no credentials.
The hook enforces the declared and downloaded sizes, including the total
batch budget. It rejects redirects.

Each attachment has a result in
`.orpheus/telegram/<batch>/<message_id>.json` under the workspace.
Read its `path` for the local file or `skipped` for the reason it is
unavailable. HTTP failures and redirects produce `file unavailable`.
If the declared size or the successful download exceeds its allowance,
the hook records `file or batch size limit exceeded`. A timeout on the
batch produces `batch deadline reached`. The original filename is metadata. Never use it as a path.

## Files sent during a run

The optional AgentBox adapter reads `AGENTBOX_API_KEY` and uses
`AGENTBOX_API_URL` for a custom endpoint. It prepares files for active
runs. Without the adapter, file requests wait for the next run.

The adapter checks the run and sandbox before connecting. AgentBox
`Connect` may extend the sandbox lifetime or resume a sandbox paused
between inspection and connection. Leave the key unset to avoid this.

The adapter starts the Python hook as the template's default user in
`import` mode. It passes the manifest in `ORPHEUS_TELEGRAM_REQUEST` and
streams files in manifest order over stdin. A signed 64-bit big-endian
length precedes each payload. The codes `-1` (size limit) and `-2`
(unavailable) carry no payload.

The deadline covers inspection through completion. The adapter checks
the run after connecting, before writing downloaded files, periodically
during writes and after completion. If interrupted it attempts to stop
the hook. Success requires an explicit `OK` line from the hook after
it publishes the results. A retry replaces results for the same batch.
