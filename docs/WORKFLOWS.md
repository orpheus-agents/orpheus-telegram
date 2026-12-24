# Workflow files

A workflow is a Markdown file with YAML front matter. The body supplies
the agent instructions. Keep tokens out of these files. Set
`telegram.token_env` to the name of the variable holding the token. Optionally set a positive
`telegram.bot_id` to reject a token that belongs to a different bot.

```markdown
---
id: ops
revision: "1"
telegram:
  token_env: OPS_BOT_TOKEN
profile: default
sandbox_template: linux
allowed_chat_ids: [-1001234567890]
allowed_user_ids: [123456789]
profile_by_tag:
  fast:
    profile: quick
---
Help the team investigate incidents. Answer in the language of the request.
```

The example shows the required fields and a [group route](ROUTING.md).
Use decimal IDs without leading zeros. Omit unused lists or write `[]`.
A bare key such as `allowed_user_ids:` is invalid.

The loader reads Markdown files in filename order without descending into
subdirectories. It skips names starting with `.` or `#`. At least one file is
required. Unknown fields, duplicate keys, duplicate workflow IDs, nulls,
floating point numbers, specific tags such as `!!int` and aliases invalidate
the set. The non-specific `!` tag uses the YAML decoder's normal type resolution.
After bot identification, the router checks ID ranges and route collisions.

Save files as UTF-8. Use lists of strings for `trigger_names`, `env_from`
and `services`. Quote names that YAML treats as other types, for example
`trigger_names: ["true", "123"]`. Service codes and environment variable
names must also follow their naming rules.

## Defaults

| Setting | Default |
| --- | --- |
| `direct_messages`, `draining` | `false` |
| `request_reactions` | `false`. Try to mark the first request with 👀 when Orpheus accepts a new run. No reactions to clarifications or completion |
| `start_on_mention`, `send_commentary_messages` | `true` |
| `trigger_names`, `trigger_name_regex` | Empty list and empty expression |
| `message_batch_window` | `0s` |
| `initial_context_token_budget` | 100,000 |
| `max_concurrent_runs` | 10 |
| `run_timeout_seconds`, `hook_timeout_seconds` | 3,600 and 120 |
| `max_session_tokens` | 100,000,000 |
| `files.service` | `telegram` |
| `files.max_file_bytes`, `files.max_image_bytes`, `files.max_batch_bytes` | 10, 20 and 100 MiB |

## Bot access

By default, only the [file hook](SANDBOX.md) receives the credentials
from `files.service`. To let the agent call the Bot API as the same bot,
include that service code in the workflow's `services` list.

```yaml
files:
  service: telegram
services: [telegram]
```

This grants the agent the bot token and all its permissions. The agent
can send messages to other chats where the bot can post. Workflow chat
allowlists only control incoming requests. Use this option only for
trusted workflows. Avoid calling `getUpdates` or setting a webhook from
the agent, as either can interrupt the connector's polling.

## Session reuse

The session revision includes `revision`, instructions, profiles and tag
mappings, templates, `services`, `env_from`, execution limits, file settings
and the preparation hook. The order of services and environment names
does not matter. Routing, trigger and scheduling changes leave this
revision intact.

## Batching and history

A zero `message_batch_window` starts one request at a time. A positive
window combines requests up to the cutoff measured from the first request.
Later requests wait for the next batch. Album parts share one position,
even if the caption arrives later.

The store keeps recent messages in PostgreSQL for session recovery.
It retains up to 256 recent rows within `initial_context_token_budget`
and preserves pending requests, unfinished albums and unresolved
clarifications. Pending work can temporarily exceed the history limit.

For albums, [Telegram places the reaction](https://core.telegram.org/bots/api#setmessagereaction)
on the first non-deleted item, even if a later caption triggered the run.

## Voice messages

Choose which native voice messages the connector can send for recognition.
OpenAI is the default provider. If you set `TRANSCRIPTION_BASE_URL`, the
configured provider receives the audio and API key instead.
Ordinary audio files still follow the [file settings](FILES.md).

```yaml
voice:
  mode: allowed
  max_duration: 10m
  show_transcription: false
```

| `voice.mode` | Recordings selected for transcription |
| --- | --- |
| `disabled` (default) | None |
| `addressed` | Authorized direct messages, explicit group requests and recordings requested by [text reply](ROUTING.md) |
| `allowed` | Also group recordings from people in `allowed_user_ids`. Group routes require a nonempty list |
| `all` | Also every other identified human speaker in the routed group or topic |

`voice.max_duration` defaults to `10m`. `voice.show_transcription` defaults
to `false`. Enabling voice requires an [application key](PROCESS.md#transcription).
Selection never grants permission to start a run.

In a group, reply to the bot or address it in a caption. In `allowed` and
`all`, the connector also checks the opening words for a configured name.
Ordinary discussion goes into the next request within the history budget.
Check Telegram privacy mode if the bot receives only replies and commands.
In `all`, restrict `allowed_user_ids` to limit who can start a run. An
empty group list lets every human participant invoke the agent.

An authorized text request replying to a voice message in the same topic
can send another person's recording to the provider even if the speaker
cannot start a run. The full transcript is required for that request.

Typed caption tags can select a profile on the first request. Speech
cannot execute commands or change profiles.

The connector processes Ogg/Opus, MP3 and M4A in memory up to the smaller
of `files.max_file_bytes` and 20 MiB. It processes four recordings at once,
one per dialog. Later requests in that dialog wait for earlier speech.
The transcript stays in PostgreSQL under the usual history limits.
A crash before saving it can cause a second billable request. Use
`/stop` to cancel pending work or `/new` to discard the dialog.

With `show_transcription: true`, the connector sends a silent reply to
each admitted voice request. The localized heading and expandable quote
are visible to everyone in the chat. The connector skips discussion,
forwards and quoted recordings. A failed preview never blocks the answer.
