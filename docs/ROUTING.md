# Workflow routing

Build one route table per Telegram bot ID returned by `getMe`. Two token
variables for the same bot share a table. Use numeric IDs for permissions.

## Route selection

| Chat | Workflow |
| --- | --- |
| Private chat or private topic | A workflow with `direct_messages: true` and the sender in `allowed_user_ids` |
| Group topic | The exact `chat_id` and `topic_id` pair in `allowed_topics`, then the group route if the pair has no match |
| Group without a topic | The workflow that lists the chat in `allowed_chat_ids` |

Each direct user, group and topic can have at most one matching route per
bot. A group route and a more specific topic route may coexist. The topic
keeps its own permissions even if the group route would allow the sender.

In a forum supergroup, [General](https://core.telegram.org/api/forum#interacting-within-topics)
has topic ID 1. Its messages can omit the topic flag. An explicit route
for topic 1 takes priority over the group route. For example, with these
two workflow fragments only user 12 can invoke the agent in General.
User 11 can invoke it in all other topics without their own routes.

```yaml
# Group workflow
allowed_chat_ids: [-1001234567890]
allowed_user_ids: [11]
```

```yaml
# General workflow for the same bot
allowed_topics: [{chat_id: -1001234567890, topic_id: 1}]
allowed_user_ids: [12]
```

## Who can invoke the agent

In a routed group, an empty `allowed_user_ids` list lets anyone who can
post as themselves invoke the agent. The router does not check membership.
Some [Telegram discussion groups](https://core.telegram.org/api/discussion#requiring-users-to-join-the-group)
allow comments from people who have not joined. Set a nonempty list to
restrict access to specific users.

Check [BotFather settings](RUN.md#run-the-telegram-connector) first.
Only bots listed in `trigger_bot_ids` can invoke the agent in groups.
Use `context_bot_ids` for bots whose messages should only supply context.
Keep the lists disjoint. Other bots are ignored. Neither list allows
commands, including `/id`. Anonymous admins and channel senders cannot
invoke the agent or issue commands.

For a forwarded message, check the person who forwarded it. The original
author grants no permissions.

A routed group can supply context from participants without invocation
rights. Outside a route the connector collects no context. The public
`/id` command is handled separately.

## When a message invokes the agent

In private chats every supported message from an authorized user invokes
the agent. In groups the default is `start_on_mention: true`. Any one of
these cues in the message or its caption is sufficient.

- Mention the bot by its current Telegram username.
- Reply to a bot message, including a progress comment. Starting a reply
  with another user's mention keeps it in the discussion unless the
  message also explicitly addresses the bot.
- Begin the first line with a configured name or a match for the Go
  regular expression in `trigger_name_regex`.

```yaml
trigger_names: [Orpheus, Орфей]
trigger_name_regex: 'ops-[0-9]+'
```

Name matching ignores case and leading spaces. A name must end at a
boundary. For example, `Orpheus, check this` matches and `Orpheus.example`
does not. Text in code blocks, inline code and quotations supplies no
mentions, names or profile tags.

Set `start_on_mention: false` to invoke on every supported message from
an authorized sender. [Voice selection](WORKFLOWS.md#voice-messages) still
applies first. With voice disabled, authorized direct requests get a notice.

Commands addressed to another bot are ignored. Only `/id` is available
outside a route. Forwarding or editing a message cannot execute a command.
A reply creates no separate dialog. A reply across topics in the same forum
uses the destination topic's permissions. A reference to the topic
creation event alone does not count as a reply to the bot.

An ordinary same-topic reply can include the original author, up to 1,024 characters
of text or caption, and a media description in `reply_context`. The quote
counts toward the context budget. If the request would exceed the token
or byte limit, the connector tries again without quotes. It never triggers commands, chooses a
profile, downloads a file or reopens a previous session. External replies
and nested quotes supply no quoted text.

With voice enabled, an authorized human's text request replying directly
to a human recording in the same topic needs its full transcript. The
speaker does not need permission to invoke the agent. With the default
policy, address the bot in the text. With `start_on_mention: false`, the
reply itself suffices. The connector reuses a stored transcript from the
original or a previous reply. Otherwise it sends the recording to the
[configured provider](PROCESS.md#transcription).
The request budget counts the transcript once, including when several
requests quote it. The connector rejects a request that cannot fit it.

New batches recheck stored bot messages and quotes against the current
lists. Removing a bot cannot recall context already submitted to Orpheus.
Use `/new` to discard the current dialog. Retries of an already dispatched
request retain its original payload and idempotency key.
