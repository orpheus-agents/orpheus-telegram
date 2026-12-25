# Run the Telegram connector

One process can serve multiple bots. Assign each bot to a single process
and give each process its own PostgreSQL database. Never share a database
between processes. Startup recovery resets dialogs and cancels runs for
bots missing from the current configuration.

The connector uses long polling and needs no public HTTP endpoint.
Disable any webhook on the same bot before starting. Keep the
[system listener](PROCESS.md#system-endpoints) on a private network.

For an offline check in CI, run
`WORKFLOWS_DIR=workflows orpheus-telegram validate-workflows`.
This checks the workflow files and duplicate workflow IDs without secrets,
a database or network access. Run `validate` with the deployment settings
to check the Orpheus catalog, bot identities, routes and policies as well.

Before polling any bot, `serve` checks the base profile and template of every
workflow and all `profile_by_tag` entries. A tag without a template inherits
`sandbox_template`. The profile, its account and the template must be active.
The template must support the profile's harness. Invalid pairs are reported
together and prevent startup. Each pass checks distinct pairs once, with up to
four concurrent requests. Increase `ORPHEUS_CATALOG_TIMEOUT` from its default
of `30s` if a complete pass needs more time. Each exact catalog response
is limited to 1 MiB after decompression. During a temporary outage
`serve` stays unready and retries after five seconds. The online `validate`
command makes one pass and exits.

Stop the previous instance, run `migrate up`, then validate and start the
new version. Migration 6 creates the command reply queue. It is required
even if migration 5 has already run and no replies are pending.
When upgrading from 0.1.0, also review bot allowlists. Add bots that only supply discussion to
`context_bot_ids`.

1. Create a Telegram bot with BotFather. For group discussions, disable
   [Privacy Mode](https://core.telegram.org/bots/features#privacy-mode)
   and re-add the bot to the group. With privacy enabled the bot may see
   only part of the conversation, including addressed commands and replies
   to its messages.
   To receive ordinary group messages from other bots, enable
   [Bot-to-Bot Communication Mode](https://core.telegram.org/bots/features#bot-to-bot-communication)
   for the connector in BotFather. Disable Group Privacy Mode or make
   the bot a group administrator. Local role lists only filter messages
   Telegram delivers.
2. Create a dedicated PostgreSQL login and make it the owner of the
   connector database. Migrations need `USAGE` and `CREATE` on the schema
   selected by the search path. The database holds private messages,
   including group discussion, so restrict access and protect backups.
3. In Orpheus v0.28.0 or later, configure a profile, a Linux sandbox
   template with Python 3 and the [Telegram service](SANDBOX.md). The service
   is required for every run. The hook checks the bot only when the input
   includes files.
4. Copy [assistant.md](../workflows/assistant.md) to
   `workflows.local/assistant.md`. Set the profile and template. Export
   the variables from [.env.dist](../.env.dist) through your environment
   or secret manager. The program does not read dotenv files.
5. Build the binary and apply migrations. Validation calls `getMe`, `getWebhookInfo` and
   checks [routes](ROUTING.md) across workflows sharing the same bot.

```sh
go build -o bin/orpheus-telegram ./cmd/orpheus-telegram
bin/orpheus-telegram migrate up
bin/orpheus-telegram validate
bin/orpheus-telegram serve
```

Ask the bot for `/id` in a private chat, group or topic. This is the only
public command. Set the desired numeric IDs in the [workflow](WORKFLOWS.md),
validate and restart. The example grants nobody access until you add IDs.
In a routed group, an empty user list allows all human senders. Use an
explicit list for agents with access to private services.

Changing the workflow that owns a chat or topic resets that dialog and
requests cancellation.

If a workflow revision changes while a session request is unresolved,
the connector checks its original key twice. If both lookups return no
match, it reports a failure. A very late run may still complete remotely.
Check Orpheus before resending a request with side effects.

A configuration error stops startup before recovery.
Rolling back the initial migration with `migrate down` drops all connector
tables. Back up the database before rolling back.

See [process settings](PROCESS.md) for all environment variables and
[PostgreSQL storage](STORAGE.md) for migration and query details.

## Conversations

Each private chat, group and topic has one current conversation. Send a
message in private or address the bot in a group by mention, name or direct
reply. Group discussion can enter the next request, including messages from
people without permission to invoke the agent.

Use a profile tag on the first request. Use `/status` to see the profile,
run state and token usage. `/stop` cancels work and retains the conversation.
`/new` cancels work and clears the local conversation, including its profile
selection. Both commands affect everyone in the current group or topic.

Comments, when enabled, and final answers appear as separate messages.
Only confirmed final answers enter the local history. A lost Telegram
acknowledgment can cause duplicate output. Retry attempts are bounded.

## Docker

Choose a published [Docker Hub tag](https://hub.docker.com/r/retailcrm/orpheus-telegram/tags)
and set `image=retailcrm/orpheus-telegram:<tag>` with the numeric tag (omit
the leading `v`). To test the current checkout, build the image locally.

```sh
make image
image=orpheus-telegram:local
```

The process runs as UID 65532.
Mount a readable workflow directory at `/app/workflows`. Put your settings
in a private env file and set `WORKFLOWS_DIR=/app/workflows`. Configure
database and Orpheus hosts that the container can reach.

```sh
docker run --rm --env-file .env "$image" migrate up
docker run --rm --env-file .env -v "$PWD/workflows.local:/app/workflows:ro" "$image" validate
docker run --rm --stop-timeout 10 --env-file .env -v "$PWD/workflows.local:/app/workflows:ro" "$image" serve
```
