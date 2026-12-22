package dialog

import (
	"strings"
	"testing"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	api "github.com/orpheus-agents/orpheus/client"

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
		if err := delivery.Stage(ctx, q, d, delivery.Source{Kind: "message", ID: uuid.New()}, "test", true, 0); err != nil {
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

func TestCompactKeepsLatestRunReceipts(t *testing.T) {
	for _, failed := range []bool{false, true} {
		ctx := t.Context()
		x, s := dispatchFixture(t)
		q := db.New(x.DB)
		p := x.Policies[s.Workflow]
		sid, rid := uuid.New(), uuid.New()
		s.Session = Snapshot{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}
		msg := &api.Message{ID: uuid.New(), RunID: rid, Role: api.Assistant, Kind: new(api.Answer), Text: "done"}
		r := &api.Run{ID: rid, Status: api.RunStatusCompleted, FinalMessage: msg}
		if failed {
			r.Status = api.RunStatusFailed
			r.FinalMessage = nil
		}
		if err := s.Apply(ctx, q, p, x.Catalog, s.Session.ID, orpheus.Event{ID: "1", Run: r}); err != nil {
			t.Fatal(err)
		}
		parts, err := q.DueParts(ctx, 10)
		if err != nil || len(parts) != 1 {
			t.Fatal(parts, err)
		}
		part := parts[0]
		if err := q.FinishPart(ctx, db.FinishPartParams{BotID: s.BotID, Kind: part.Kind, SourceID: part.SourceID, Part: 1, TelegramMessageID: new(int64(11))}); err != nil {
			t.Fatal(err)
		}
		if err := x.Compact(ctx, s.ID); err != nil {
			t.Fatal(err)
		}
		event := orpheus.Event{ID: "2", Message: msg}
		if failed {
			r.Usage.TotalTokens = 50
			event = orpheus.Event{ID: "2", Run: r}
		}
		if _, err := x.locked(ctx, s.ID, func(q *db.Queries, s *State) error { return s.Apply(ctx, q, p, x.Catalog, s.Session.ID, event) }); err != nil {
			t.Fatal(err)
		}
		if due, err := q.DueParts(ctx, 10); err != nil || len(due) != 0 {
			t.Fatal("restaged completed output", err)
		}
	}
}

func TestCompactMultipartAndHistory(t *testing.T) {
	ctx := t.Context()
	x, s := dispatchFixture(t)
	p := x.Policies[s.Workflow]
	p.Workflow.InitialContextTokens = 1
	x.Policies[s.Workflow] = p
	q := db.New(x.DB)
	s.ProcessedThrough = 2
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	rid := uuid.New()
	s.Session.Latest = conversation.Run{ID: rid.String(), Status: "completed"}
	if err := delivery.Stage(ctx, q, s.Dialog, delivery.Source{Kind: "message", ID: uuid.New(), RunID: rid}, strings.Repeat("x", 4500), true, 0); err != nil {
		t.Fatal(err)
	}
	parts, err := q.DueParts(ctx, 10)
	if err != nil || len(parts) != 1 {
		t.Fatal(err)
	}
	part := parts[0]
	finish := db.FinishPartParams{BotID: s.BotID, Kind: part.Kind, SourceID: part.SourceID, Part: 1, TelegramMessageID: new(int64(11))}
	if err := q.FinishPart(ctx, finish); err != nil {
		t.Fatal(err)
	}
	finish.Part, finish.TelegramMessageID, finish.RetryAt = 2, nil, new(time.Now().Add(time.Hour))
	if err := q.FinishPart(ctx, finish); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		if err := x.Compact(ctx, s.ID); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := x.DB.QueryRow(ctx, "SELECT count(*) FROM deliveries").Scan(&count); err != nil || count != want {
			t.Fatal(count, err)
		}
	}
	check(2)
	key := uuid.New()
	s.Submit = &Submission{Operation: orpheus.Operation{Key: key}, Batch: conversation.Batch{First: 3, Through: 3}}
	if err := s.Accepted(ctx, q, key, api.Accepted{SessionID: uuid.New(), RunID: uuid.New(), MessageID: uuid.New()}); err != nil {
		t.Fatal(err)
	}
	retry, err := q.LockPart(ctx, db.LockPartParams{BotID: s.BotID, Kind: part.Kind, SourceID: part.SourceID, Part: 2})
	if err != nil || !retry.RunID.Valid || retry.RunID.Bytes != rid || retry.RetryAt == nil {
		t.Fatal(retry, err)
	}
	rows, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: s.ID, Through: 4})
	if err != nil || len(rows) != 2 {
		t.Fatal("expected protected triggers only", len(rows), err)
	}
	finish.RetryAt, finish.TelegramMessageID = nil, new(int64(12))
	if err := q.FinishPart(ctx, finish); err != nil {
		t.Fatal(err)
	}
	check(0)
}
