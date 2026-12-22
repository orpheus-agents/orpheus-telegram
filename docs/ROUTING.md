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

## Who can invoke the agent

In a routed group, an empty `allowed_user_ids` list lets anyone who can
post as themselves invoke the agent. The router does not check membership.
Some [Telegram discussion groups](https://core.telegram.org/api/discussion#requiring-users-to-join-the-group)
allow comments from people who have not joined. Set a nonempty list to
restrict access to specific users.

Only bots listed in `trigger_bot_ids` can invoke the agent in groups.
The connector's own bot, anonymous admins and channel senders cannot.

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
- Reply to a bot message, including a progress comment.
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
an authorized sender. Voice messages never start a run. A direct voice
request from an authorized sender gets a notice.

Commands addressed to another bot are ignored. Only `/id` is available
outside a route. Forwarding or editing a message cannot execute a command.
A reply creates no separate dialog. Only messages marked as topic
messages use a topic ID.
