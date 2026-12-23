package migrations

import (
	"database/sql"
	"testing"

	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
)

func TestInvalidCommand(t *testing.T) {
	if err := Run(t.Context(), "", "reset"); err == nil {
		t.Fatal("unexpected reset")
	}
}

func TestSchema(t *testing.T) {
	ctx := t.Context()
	scoped := testdb.Schema(t)
	migrate := func(command string) {
		t.Helper()
		if err := Run(ctx, scoped, command); err != nil {
			t.Fatal(err)
		}
	}
	migrate("up")
	migrate("up")
	local, err := sql.Open("pgx", scoped)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close() }()
	exec := func(query string, ok bool) {
		t.Helper()
		if _, err := local.ExecContext(ctx, query); (err == nil) != ok {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec("INSERT INTO bots (bot_id) VALUES (9),(10)", true)
	const dialog = "INSERT INTO dialogs (bot_id,chat_id,workflow) VALUES (9,-1001234567890,'ops')"
	exec(dialog, true)
	exec(dialog, false)
	exec("INSERT INTO dialogs (bot_id,chat_id,topic_id,workflow) VALUES (9,-1001234567890,42,'ops')", true)
	exec("UPDATE dialogs SET processed_through=1", false)
	const insert = "INSERT INTO messages (dialog_id,seq,part,telegram_message_id,sent_at,body,media_group_id) VALUES "
	exec(insert+"(1,1,1,100,now(),'A1','album'),(1,2,1,101,now(),'B',null),(1,1,2,102,now(),'A2','album')", true)
	exec(insert+"(1,3,1,102,now(),'duplicate',null)", false)
	verifyMessages := func() {
		t.Helper()
		var order string
		if err := local.QueryRowContext(ctx, "SELECT string_agg(body, ',' ORDER BY seq, part) FROM messages").Scan(&order); err != nil || order != "A1,A2,B" {
			t.Fatal(order, err)
		}

	}
	verifyMessages()
	const delivery = "INSERT INTO deliveries (dialog_id,generation,kind,source_id,part,body,rich,is_final,bot_id) VALUES (1,1,'run_status',gen_random_uuid(),1,'error',false,false,"
	exec(delivery+"9)", true)
	exec(delivery+"10)", false)
	exec("UPDATE deliveries SET failed=true,retry_at=now()", false)
	exec("INSERT INTO retired_groups VALUES (9,-1),(10,-1)", true)
	exec("INSERT INTO retired_groups VALUES (9,-1)", false)
	exec("SELECT 'messages_voice_quotes'::regclass", true)
	migrate("down")
	exec("SELECT 'messages_voice_quotes'::regclass", false)
	exec("SELECT pending_voice, voice_seconds FROM messages", true)
	migrate("down")
	exec("SELECT pending_voice FROM messages", false)
	exec("SELECT * FROM command_replies", true)
	migrate("down")
	exec("SELECT * FROM command_replies", false)
	exec("SELECT run_id FROM deliveries", true)
	migrate("down")
	exec("SELECT * FROM retired_groups", false)
	exec("SELECT run_id FROM deliveries", false)
	exec("SELECT reply_context FROM messages", true)
	migrate("down")
	exec("SELECT reply_context FROM messages", false)
	exec("UPDATE deliveries SET reply_to = 0", false)
	exec("UPDATE deliveries SET reply_to = 42", true)
	migrate("down")
	exec("SELECT reply_to FROM deliveries", false)
	verifyMessages()
	indexes := []string{"messages_triggers", "messages_pending", "messages_albums", "messages_ready"}
	for _, cmd := range []string{"down", "up", "down"} {
		migrate(cmd)
		if cmd == "up" {
			migrate("down")
			migrate("down")
			migrate("down")
			migrate("down")
			migrate("down")
			migrate("down")
		}
		verifyMessages()
		for _, idx := range indexes {
			var exists bool
			if err := local.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", idx).Scan(&exists); err != nil || exists != (cmd == "up") {
				t.Fatal(cmd, idx, exists, err)
			}
		}
	}
	for _, command := range []string{"down", "up"} {
		migrate(command)
		for _, table := range []string{"bots", "dialogs", "messages", "deliveries"} {
			var exists bool
			if err := local.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil || exists != (command == "up") {
				t.Fatal(command, table, exists, err)
			}
		}
	}
}
