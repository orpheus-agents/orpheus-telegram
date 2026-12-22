package dialog

import (
	"testing"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

func TestRetireCompletedOnly(t *testing.T) {
	pool := database(t)
	ctx := t.Context()
	q := db.New(pool)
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
	for range 2 {
		if err := delivery.Stage(ctx, q, d, "message", uuid.New(), "test", true); err != nil {
			t.Fatal(err)
		}
	}
	parts, err := q.DueParts(ctx, 10)
	if err != nil || len(parts) != 2 {
		t.Fatal(err)
	}
	p := parts[0]
	if err := q.FinishPart(ctx, db.FinishPartParams{BotID: 9, Kind: p.Kind, SourceID: p.SourceID, Part: 1, TelegramMessageID: new(int64(11))}); err != nil {
		t.Fatal(err)
	}
	x := Executor{DB: pool}
	if err := x.Compact(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM deliveries").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if remaining, err := q.DueParts(ctx, 10); err != nil || len(remaining) != 1 || remaining[0].SourceID != parts[1].SourceID {
		t.Fatal(remaining, err)
	}
}
