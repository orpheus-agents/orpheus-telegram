package store

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

func TestPendingVoice(t *testing.T) {
	q, d := testDialog(t)
	ctx, now := t.Context(), time.Now()
	add := func(id int64, voice []byte, edit bool) {
		t.Helper()
		err := Record(ctx, q, &d, 0, db.InsertMessageParams{TelegramMessageID: id, SentAt: now, PendingVoice: voice, IsTrigger: voice == nil}, edit, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	a := []byte(`{"id":1}`)
	add(1, nil, false)
	d.NextActionAt = nil
	add(2, a, false)
	if d.NextActionAt == nil {
		t.Fatal("no wake")
	}
	add(2, a, false)
	add(3, nil, false)
	if d.LastSeq != 3 {
		t.Fatal(d.LastSeq)
	}
	if rows, err := q.TriggerPage(ctx, db.TriggerPageParams{DialogID: d.ID}); err != nil || len(rows) != 1 || rows[0].Seq != 1 {
		t.Fatal(rows, err)
	}
	d.ProcessedThrough = 1
	if err := Prune(ctx, q, d, 1, now); err != nil {
		t.Fatal(err)
	}
	if m, err := q.FirstVoice(ctx, d.ID); err != nil || m.Seq != 2 {
		t.Fatal(m, err)
	}
	pending := func() []byte {
		m, err := q.FirstVoice(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return m.PendingVoice
	}
	before := pending()
	add(2, a, true)
	after := pending()
	finish := func(meta []byte, want int64) {
		t.Helper()
		n, err := q.FinishVoice(ctx, db.FinishVoiceParams{DialogID: d.ID, Seq: 2, PendingVoice: meta, Body: "hello", VoiceSeconds: 5, IsTrigger: true})
		if err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	finish(before, 0)
	finish(after, 1)
	finish(after, 0)
	if rows, err := q.TriggerPage(ctx, db.TriggerPageParams{DialogID: d.ID, ProcessedThrough: 1}); err != nil || len(rows) != 2 || rows[0].VoiceSeconds != 5 || rows[0].Body != "hello" {
		t.Fatal(rows, err)
	}
	add(4, a, false)
	if n, err := q.WithdrawQueued(ctx, db.WithdrawQueuedParams{DialogID: d.ID, ProcessedThrough: 1}); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if _, err := q.FirstVoice(ctx, d.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if err := q.ClearMessages(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	d.LastSeq, d.ProcessedThrough = 1, 0
	add(5, a, false)
	finish(after, 0)
	finish(pending(), 1)
}
