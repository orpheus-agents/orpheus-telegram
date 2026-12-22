package db

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

// TestPlans logs actual sqlc plans. Plan choices vary by PostgreSQL version
// and table statistics, so this opt-in experiment does not assert node names.
func TestPlans(t *testing.T) {
	if os.Getenv("TEST_QUERY_PLANS") != "1" {
		t.Skip("large plan fixture")
	}
	ctx := t.Context()
	dsn := testdb.Schema(t)
	migrate := func(command string) {
		t.Helper()
		if err := migrations.Run(ctx, dsn, command); err != nil {
			t.Fatal(err)
		}
	}
	migrate("up")
	migrate("down") // Group retirement and run IDs
	migrate("down") // Reply context
	migrate("down") // Reply address
	migrate("down") // Message indexes
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	_, err = c.Exec(ctx, `
 INSERT INTO bots(bot_id) VALUES(1);
 INSERT INTO dialogs(bot_id,workflow,chat_id,last_seq)
 SELECT 1,'dev',-i,CASE WHEN i=42 THEN 10010 ELSE 10 END
 FROM generate_series(1,100000) i;
 INSERT INTO messages(dialog_id,seq,telegram_message_id,sent_at,body,is_trigger,media_group_id,ready_at,clarification)
 SELECT d.id,n,n+100,now(),repeat('x',64),d.id%100=0 AND n=10,
 CASE WHEN d.id%500=0 AND n=5 THEN 'B' END,
 CASE WHEN d.id%500=0 AND n=5 THEN now() END,
 CASE WHEN d.id%1000=0 AND n=1 THEN '{}'::jsonb END
 FROM dialogs d CROSS JOIN LATERAL generate_series(1,d.last_seq) n;
 INSERT INTO deliveries(bot_id,dialog_id,generation,kind,source_id,part,body,rich,is_final,retry_at)
 SELECT 1,i,1,'message',gen_random_uuid(),1,'answer',false,true,
 CASE WHEN i%100=0 THEN now() END FROM generate_series(1,20000) i;
 ANALYZE deliveries; ANALYZE dialogs; ANALYZE messages;`)
	if err != nil {
		t.Fatal(err)
	}
	explain := func(query string, args ...any) {
		t.Helper()
		rows, err := c.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			t.Log(line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now()
	for _, stage := range []string{"before", "after"} {
		if stage == "after" {
			migrate("up")
		}
		t.Log(stage)
		if stage == "after" {
			explain(dueSends, []int64{100, 200})
			explain(discardProgress, 100, 1)
			explain(queueStats)
			if _, err := c.Exec(ctx, "INSERT INTO retired_groups SELECT 1, -i FROM generate_series(1,10000) i; ANALYZE retired_groups"); err != nil {
				t.Fatal(err)
			}
			explain(lockCursor, 1, []int64{-1, -42, -20000})
			explain(discardStaleProgress)
		}
		explain(albumTail, 42, "album", 0)
		explain(protectedPosition, 42, now, 0)
	}
}
