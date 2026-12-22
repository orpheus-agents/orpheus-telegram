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
