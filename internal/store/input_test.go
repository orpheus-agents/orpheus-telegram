package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

func testDialog(t *testing.T) (*db.Queries, db.Dialog) {
	q, d, _ := beginDialog(t)
	return q, d
}

func beginDialog(t *testing.T) (*db.Queries, db.Dialog, pgx.Tx) {
	t.Helper()
	ctx := t.Context()
	dsn := testdb.Schema(t)
	if err := migrations.Run(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	q := db.New(tx)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"}); err != nil {
		t.Fatal(err)
	}
	d, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	return q, d, tx
}

func TestAlbumAcrossPages(t *testing.T) {
	q, d, tx := beginDialog(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	add := func(id int64, group *string, body string, edit bool, frozen int64) {
		t.Helper()
		err := Record(ctx, q, &d, frozen, db.InsertMessageParams{TelegramMessageID: id, Body: body, MediaGroupID: group, SentAt: now, IsTrigger: id == 2}, edit, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	add(1, new("A"), "first", false, 0)
	add(2, nil, "between", false, 0)
	if d.NextActionAt == nil || !d.NextActionAt.Equal(now) {
		t.Fatal(d)
	}
	if err := Save(ctx, q, d); err != nil {
		t.Fatal(err)
	}
	conn := tx.Conn()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Rollback(context.Background()) })
	q = db.New(next)
	d, err = q.LockDialogByID(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Millisecond * 200)
	add(3, new("A"), "last", false, 0)
	deadline := now.Add(time.Second)
	now = now.Add(time.Second)
	add(3, new("A"), "duplicate", false, 0)
	add(3, new("A"), "edit", true, 0)
	add(2, nil, "edit frozen", true, 2)
	add(99, nil, "unknown", true, 0)
	add(4, new("A"), "late", false, 2)
	rows, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: d.ID, Through: d.LastSeq})
	if err != nil || len(rows) != 4 || rows[1].Seq != 1 || rows[1].Part != 2 || rows[1].Body != "edit" || !rows[1].ReadyAt.Equal(deadline) || rows[2].Body != "between" || rows[3].Seq != 3 {
		t.Fatal(rows, err)
	}
}

func TestRecordEditCue(t *testing.T) {
	ctx := t.Context()
	q, d := testDialog(t)
	now := time.Now()
	m := db.InsertMessageParams{TelegramMessageID: 14, Body: "passive", SentAt: now}
	if err := Record(ctx, q, &d, 0, m, false, now); err != nil || d.NextActionAt != nil {
		t.Fatal(err)
	}
	m.Body = "request"
	m.IsTrigger = true
	if err := Record(ctx, q, &d, 0, m, true, now); err != nil || d.NextActionAt == nil {
		t.Fatal(err)
	}
	d.ProcessedThrough = d.LastSeq
	d.NextActionAt = nil
	m.Body = "late"
	if err := Record(ctx, q, &d, 0, m, true, now); err != nil || d.NextActionAt != nil {
		t.Fatal(err)
	}
	row, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: d.ID, TelegramMessageID: 14})
	if err != nil || row.Body != "request" || !row.IsTrigger {
		t.Fatal(row, err)
	}
}

func TestExcludedPartReservesAlbumPosition(t *testing.T) {
	q, d, tx := beginDialog(t)
	ctx := t.Context()
	now := time.Now()
	for id := int64(1); id <= 3; id++ {
		if id == 3 {
			if _, err := tx.Exec(ctx, "UPDATE messages SET excluded=true WHERE dialog_id=$1 AND part=2", d.ID); err != nil {
				t.Fatal(err)
			}
		}
		if err := Record(ctx, q, &d, 0, db.InsertMessageParams{TelegramMessageID: id, MediaGroupID: new("A"), SentAt: now}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	m, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: d.ID, TelegramMessageID: 3})
	if err != nil || m.Seq != 1 || m.Part != 3 {
		t.Fatal(m, err)
	}
}

func TestPruneProtectsPendingContext(t *testing.T) {
	q, d := testDialog(t)
	now := time.Now()
	ctx := t.Context()
	for i := int64(1); i <= 600; i++ {
		if err := Record(ctx, q, &d, 0, db.InsertMessageParams{TelegramMessageID: i, Body: "x", SentAt: now, IsTrigger: i == 500}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	check := func(first int64) {
		t.Helper()
		if err := Prune(ctx, q, d, 110, now); err != nil {
			t.Fatal(err)
		}
		rows, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: d.ID, Through: d.LastSeq})
		if err != nil || len(rows) == 0 || rows[0].Seq != first {
			t.Fatal(len(rows), err)
		}
	}
	d.PendingOperation = []byte("{}")
	check(1)
	d.PendingOperation = nil
	check(490)
	d.ProcessedThrough = 500
	check(591)
}

func TestPruneCountsPhysicalAlbumParts(t *testing.T) {
	q, d, tx := beginDialog(t)
	ctx := t.Context()
	now := time.Now()
	for id := int64(1); id <= 257; id++ {
		var group *string
		if id >= 256 {
			group = new("A")
		}
		if err := Record(ctx, q, &d, 0, db.InsertMessageParams{TelegramMessageID: id, MediaGroupID: group, Body: "x", SentAt: now}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE messages SET excluded=true,body=repeat('x',100000) WHERE telegram_message_id=256"); err != nil {
		t.Fatal(err)
	}
	if err := Prune(ctx, q, d, 3000, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	var count, first, last int
	if err := tx.QueryRow(ctx, "SELECT count(*),min(telegram_message_id),max(telegram_message_id) FROM messages").Scan(&count, &first, &last); err != nil || count != 256 || first != 2 || last != 257 {
		t.Fatal(count, first, last, err)
	}
}

func TestPruneProtectsExcludedTail(t *testing.T) {
	q, d, tx := beginDialog(t)
	ctx := t.Context()
	now := time.Now()
	add := func(id int64, at time.Time) {
		t.Helper()
		if err := Record(ctx, q, &d, 0, db.InsertMessageParams{TelegramMessageID: id, MediaGroupID: new("A"), SentAt: at}, false, at); err != nil {
			t.Fatal(err)
		}
	}
	add(1, now.Add(-1100*time.Millisecond))
	add(2, now.Add(-200*time.Millisecond))
	if _, err := tx.Exec(ctx, "UPDATE messages SET excluded=true WHERE part=2"); err != nil {
		t.Fatal(err)
	}
	if err := Prune(ctx, q, d, 1, now); err != nil {
		t.Fatal(err)
	}
	add(3, now)
	tail, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: d.ID, TelegramMessageID: 3})
	if err != nil || tail.Seq != 1 || tail.Part != 3 {
		t.Fatal(tail, err)
	}
}
