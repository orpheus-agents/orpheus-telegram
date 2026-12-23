# PostgreSQL storage

Use a dedicated database for the Telegram connector. It can share a
PostgreSQL server with Orpheus. The connector embeds its Goose migrations.
The first migration creates four tables.

| Table | Contents |
| --- | --- |
| `bots` | Long polling position and last update time per bot |
| `dialogs` | Chat and topic scope, generation, input cursor, session and pending work |
| `messages` | Recent conversation and file references. Album parts share a sequence position |
| `deliveries` | Outgoing parts, notices, retry times and Telegram message IDs |

The connector does not need to store file bytes, bot tokens or Telegram
download URLs. Rolling back the first migration drops the connector tables
and their data.

After `/stop`, either the event stream or a run lookup can deliver the terminal
snapshot first. Both paths save usage and queue the final answer in the same
transaction that clears cancellation. A status-only response triggers a lookup
for a retained run. Only stream events advance the cursor. A late update cannot
reactivate the run or repeat the command reply. The connector keeps the highest
token count observed for that run, even if an older terminal event follows
the lookup. A reset discards the old output.

## Test migrations

Run `make test-integration` to start the disposable PostgreSQL service and
exercise migrations in an isolated schema. The service uses a memory-backed
data directory with no published port. To stop it, run
`docker compose --profile test rm -sf test-db`.

## SQL queries

Edit SQL in `internal/store/queries`. Run `make generate` to update the
pgx bindings in `internal/store/db`. The checks regenerate them in a
temporary directory and compare the result with the working tree.

Lock the dialog in the same transaction that changes its messages or
cursor. The caller supplies the last frozen position for edits and a safe
upper bound for trimming. Trim at most 256 rows at a time. Physical row
addresses stay within a single SQL statement.

Each pending recording gets a new revision UUID on insert and edit, even
when its file metadata stays the same. Complete it under the dialog lock
with the exact pending JSON read before the download. Ignore a zero row
count. Edits and resets can reuse the same sequence number.

## Query plans

Use `EXPLAIN (ANALYZE, BUFFERS)` on a disposable database after `ANALYZE`.
Check empty and busy queues, a long discussion with no requests, and an
album lookup with no match. Run writes in a transaction and roll it back.

The due queues use `dialogs_due` and `deliveries_due`. Recent history
uses the message primary key in reverse order.

Five partial indexes cover sparse lookups.

| Query | Plan after migration 7 |
| --- | --- |
| `AlbumTail` | Backward index-only scan on `messages_albums`, including excluded parts |
| `ProtectedPosition` | Independent lookups on `messages_triggers`, `messages_ready`, `messages_pending` and `messages_voice` |
| `FirstVoice` | Index scan on `messages_voice` |

Reproduce the comparison on PostgreSQL 16 with `make test-integration`,
then run the following command while the disposable database is up.

```sh
docker compose run --rm --no-deps tools env \
  TEST_DATABASE_URL='postgres://tester:localtest@test-db/telegram_test?sslmode=disable' \
  TEST_QUERY_PLANS=1 go test -count=1 -v -run '^TestPlans$' ./internal/store/db
```

The test uses the generated SQL with 100,000 dialogs and 1,010,000
messages. With 20,000 delivery rows, the scheduler read 64 eligible
parts using `deliveries_due` and joined their destinations via
`dialogs_pkey`. No extra sort was required.

Dialog 42 starts with 10,010 ordinary messages. The second stage adds a
pending recording at position 9,800. Before migration 2 both
primary key scans discarded 10,010 rows each. After migration neither
plan discarded a row. Plans depend on table statistics and PostgreSQL
version. Compare the actual plans when changing a query or index.

## Delivery receipts

Migration 6 adds `command_replies`. The sender takes the oldest reply per
address using `command_replies_address` and rechecks access before waiting
for a retry. A revoked sender cannot block other users' answers.

Both send queues claim an attempt for one minute before calling Telegram.
This covers the 45-second HTTP timeout. A result can update only its own
attempt. During shutdown the sender has five seconds to save a receipt,
a permanent failure or a retry deadline. An interrupted command send with
no response keeps its lease. After a crash the next owner waits for the
lease to expire before trying again, up to three attempts in total.

The event cursor filters repeated event IDs. A later event can still name
the same source, so keep receipts by bot, kind and source ID until another
run replaces the current run or the dialog resets. Completed rejection
notices can be removed once the corresponding request has left the queue.
Keep all parts of a delivery while any part has a scheduled retry.

Discarding unsent commentary uses the existing `deliveries_dialog` index
on the dialog and generation. Published receipts stay in place.

On upgrade, recovery removes pending comments for answered, stopped or
inactive dialogs before starting senders. It keeps active commentary,
sent receipts, pending answers and notices for retained routes. This
also covers retries scheduled by older versions whose terminal events
will never replay. New events enforce the same rule under the dialog
lock. Dispatch checks every receipt, including sends queued before upgrade.

Migration 5 records retired groups by bot and old chat ID. Migration updates
commit the retirement, reset and cursor together. On each page the cursor
query checks group IDs against the composite primary key. Delayed messages
cannot restart old work after a restart. The optional delivery run ID
belongs to the event that created the part and survives retries.

The background queue sample uses `messages_triggers` to find pending
requests. The plan fixture selected 1,000 triggers from 1,010,000 messages.

## Recovery during transcription

Resume an active event stream before waiting for a recording. A blocked
provider must leave the stream free to deliver comments and the answer.
`TestWatchDuringVoiceRecovery` checks both requests in flight after restart.
A pending recording within the first request's batch window holds that
batch until recognition finishes. A later one waits for the next batch.

Migration 8 indexes retained voice quotes by dialog and reply target.
On the plan fixture, both a hit and a miss in a 10,010-message dialog
use `messages_voice_quotes`. A failed database lookup leaves the
request pending for retry.
