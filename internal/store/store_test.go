package store_test

import (
	"testing"
	"time"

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
	if ds, err := q.LockGroup(ctx, db.LockGroupParams{BotID: 9, ChatID: -1}); err != nil || len(ds) != 1 {
		t.Fatalf("group %+v %v", ds, err)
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
	if n, err := q.TrimMessages(ctx, db.TrimMessagesParams{DialogID: id, Through: 280}); err != nil || n != 256 {
		t.Fatal(n, err)
	}
	if err := q.ClearMessages(ctx, id); err != nil {
		t.Fatal(err)
	}
}
