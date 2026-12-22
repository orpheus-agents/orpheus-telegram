package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

func TestDialogQueries(t *testing.T) {
	ctx := t.Context()
	dsn := testdb.Schema(t)
	if err := migrations.Run(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	q := db.New(conn)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		q := q.WithTx(tx)
		if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"}); err != nil {
			return err
		}
		d, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"})
		if err != nil {
			return err
		}
		if err := q.SaveDialog(ctx, db.SaveDialogParams{ID: d.ID, Generation: 1, LastSeq: 300, NextActionAt: &now}); err != nil {
			return err
		}
		return q.SaveCursor(ctx, db.SaveCursorParams{BotID: 9, NextOffset: new(int64(11)), LastUpdateAt: &now})
	})
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := q.BotCursor(ctx, 9)
	if err != nil || cursor.NextOffset == nil || *cursor.NextOffset != 11 {
		t.Fatalf("cursor %+v %v", cursor, err)
	}
	ids, err := q.DueDialogs(ctx, 32)
	if err != nil || len(ids) != 1 {
		t.Fatalf("due %v %v", ids, err)
	}
	id := ids[0]
	if d, err := q.LockDialogByID(ctx, id); err != nil || d.LastSeq != 300 {
		t.Fatalf("dialog %+v %v", d, err)
	}
	other := checkGroupLocks(t, conn, dsn, id)
	if _, err := q.InsertMessage(ctx, db.InsertMessageParams{DialogID: other, Seq: 1, Part: 1, TelegramMessageID: 101, SentAt: now, Tags: []string{}}); err != nil {
		t.Fatal(err)
	}
	for n := int64(1); n <= 300; n++ {
		m := db.InsertMessageParams{DialogID: id, Seq: n, Part: 1, TelegramMessageID: n + 100, SentAt: now, Tags: []string{}, Outgoing: n == 299}
		if count, err := q.InsertMessage(ctx, m); err != nil || count != 1 {
			t.Fatalf("insert %d %v", count, err)
		}
		if n == 1 {
			m.Seq = 301
			if count, err := q.InsertMessage(ctx, m); err != nil || count != 0 {
				t.Fatalf("duplicate %d %v", count, err)
			}
		}
	}
	for _, seq := range []int64{298, 299, 300} {
		n, err := q.EditMessage(ctx, db.EditMessageParams{DialogID: id, TelegramMessageID: seq + 100, Body: "edit", Tags: []string{}, FrozenThrough: 298})
		if err != nil || (n == 1) != (seq == 300) {
			t.Fatalf("edit %d %d %v", seq, n, err)
		}
	}
	m, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: id, TelegramMessageID: 400})
	if err != nil || m.Body != "edit" {
		t.Fatal(m, err)
	}
	recent, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: id, Through: 300})
	if err != nil || len(recent) != 256 || recent[0].Seq != 300 || recent[255].Seq != 45 {
		t.Fatal(len(recent), err)
	}
	fresh, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: id, ProcessedThrough: 297, Through: 300})
	if err != nil || len(fresh) != 2 || fresh[0].Seq != 298 || fresh[1].Seq != 300 {
		t.Fatal(fresh, err)
	}
	for i, count := range []int64{256, 24} {
		if n, err := q.TrimMessages(ctx, db.TrimMessagesParams{DialogID: id, Through: 280}); err != nil || n != count {
			t.Fatal(n, err)
		}
		rows, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: id, Through: 300})
		if err != nil || len(rows) != []int{44, 20}[i] {
			t.Fatal(len(rows), err)
		}
		for j, row := range rows {
			if row.Seq != 300-int64(j) {
				t.Fatal(row.Seq)
			}
		}
		rows, err = q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: other, Through: 300})
		if err != nil || len(rows) != 1 || rows[0].Seq != 1 {
			t.Fatal(rows, err)
		}
	}
	if err := q.ClearMessages(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func checkGroupLocks(t *testing.T, conn *pgx.Conn, dsn string, id int64) int64 {
	t.Helper()
	ctx := t.Context()
	q := db.New(conn)
	if err := q.EnsureBot(ctx, 10); err != nil {
		t.Fatal(err)
	}
	ids := []int64{id}
	for _, params := range []db.EnsureDialogParams{
		{BotID: 9, ChatID: -1, TopicID: 42, Workflow: "other"},
		{BotID: 9, ChatID: -1, TopicID: 1, Workflow: "ops"},
		{BotID: 9, ChatID: -2, Workflow: "ops"},
		{BotID: 10, ChatID: -1, Workflow: "ops"},
	} {
		if err := q.EnsureDialog(ctx, params); err != nil {
			t.Fatal(err)
		}
		d, err := q.LockDialog(ctx, db.LockDialogParams(params))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.ID)
	}
	probe, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close(ctx) }()
	check := func(id int64, locked bool) {
		t.Helper()
		_, err := probe.Exec(ctx, "SELECT id FROM dialogs WHERE id=$1 FOR UPDATE NOWAIT", id)
		pg, ok := errors.AsType[*pgconn.PgError](err)
		if locked && (!ok || pg.Code != "55P03") || !locked && err != nil {
			t.Fatal(id, err)
		}
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := q.WithTx(tx).LockGroup(ctx, db.LockGroupParams{BotID: 9, ChatID: -1})
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	for i, d := range rows {
		if d.ID != ids[i] {
			t.Fatal(rows)
		}
	}
	for i, id := range ids {
		check(id, i < 3)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		check(id, false)
	}
	return ids[3]
}
