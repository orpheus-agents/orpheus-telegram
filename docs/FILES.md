# Incoming Telegram files

The message extractor keeps a file reference and metadata. Telegram's
`file_id` identifies the download. The connector does not persist the
temporary download URL or the file bytes.

| Message | Selection |
| --- | --- |
| Photo | Highest resolution within the known image and batch limits |
| Document | Original file. Image MIME types use the image limit |
| Audio or video | Original file under the file limit |
| Voice, video note, sticker or animation | No file reference |

If every photo size exceeds the limit, the extractor retains a reference
to report the skipped file. A missing size still requires a byte limit
during download. Treat the displayed file name as untrusted metadata.

A forwarded message keeps the current sender and the source separately.
Hidden senders have a display name only. The original source never grants
permission to run the agent.
