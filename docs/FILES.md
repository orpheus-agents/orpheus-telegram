# Incoming Telegram files

The message extractor keeps a file reference and metadata. Telegram's
`file_id` identifies the download. The connector does not persist the
temporary download URL or the file bytes.

| Message | Selection |
| --- | --- |
| Photo | Highest resolution within the known image and batch limits |
| Document | Original file. Image MIME types use the image limit |
| Audio or video | Original file under the file limit |
| Native voice | [Optional transcription](WORKFLOWS.md#voice-messages) in the connector |
| Video note, sticker or animation | No file reference |

If every photo size exceeds the limit, the extractor retains a reference
to report the skipped file. A missing size still requires a byte limit
during download. Treat the displayed file name as untrusted metadata.

A forwarded message keeps the current sender and the source separately.
Hidden senders have a display name only. The original source never grants
permission to run the agent.

For a clarification during a run, the connector can download a file for
AgentBox import. It uses the same proxy and redirect policy as the bot.
The download checks both advertised sizes and the actual response length.
It buffers one file at a time, capped at 20 MiB and the remaining budget.

## Voice processing budget

A voice worker shares one two-minute deadline across the Telegram download
and transcription. The client retries HTTP 429 once. It rejects a wait of
two minutes or longer, or one that reaches the caller's deadline, with
`ErrLimited`. It never replays a POST after an ambiguous network failure.
