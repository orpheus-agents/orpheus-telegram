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

## Query plans

Use `EXPLAIN (ANALYZE, BUFFERS)` on a disposable database after `ANALYZE`.
Check empty and busy queues, a long discussion with no requests, and an
album lookup with no match. Run writes in a transaction and roll it back.

The due queues use `dialogs_due` and `deliveries_due`. Recent history
uses the message primary key in reverse order. Three partial indexes
cover sparse lookups in a long dialog.

| Index | Lookup |
| --- | --- |
| `messages_triggers` | First pending requests in sequence order |
| `messages_pending` | Clarifications awaiting a delivery decision |
| `messages_albums` | Last allocated part of an album, including excluded parts |

On PostgreSQL 16 with 100,000 dialogs and 1,010,000 messages, each
unsuccessful lookup in a 10,010-message dialog filtered out all 10,010
rows before the second migration. With the partial indexes, each plan
filtered out zero rows. The planner can choose other scans for small tables.
