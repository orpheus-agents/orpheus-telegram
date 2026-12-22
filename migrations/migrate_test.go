package migrations

import (
	"database/sql"
	"net/url"
	"os"
	"testing"
)

func TestInvalidCommand(t *testing.T) {
	if err := Run(t.Context(), "", "reset"); err == nil {
		t.Fatal("unexpected reset")
	}
}

func TestSchema(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Fragment != "" {
		t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	ctx := t.Context()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var schema string
	if err := db.QueryRowContext(ctx, "SELECT 'test_' || replace(gen_random_uuid()::text, '-', '')").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	scoped := u.String()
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
	var order string
	if err := local.QueryRowContext(ctx, "SELECT string_agg(body, ',' ORDER BY seq, part) FROM messages").Scan(&order); err != nil || order != "A1,A2,B" {
		t.Fatal(order, err)
	}
	const delivery = "INSERT INTO deliveries (dialog_id,generation,kind,source_id,part,body,rich,is_final,bot_id) VALUES (1,1,'run_status',gen_random_uuid(),1,'error',false,false,"
	exec(delivery+"9)", true)
	exec(delivery+"10)", false)
	exec("UPDATE deliveries SET failed=true,retry_at=now()", false)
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
