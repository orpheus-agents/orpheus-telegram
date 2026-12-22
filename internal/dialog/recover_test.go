package dialog

import (
	"testing"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

func TestRecover(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	q := db.New(pool)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, topic := range []int64{42, 43} {
		key := db.EnsureDialogParams{BotID: 9, ChatID: -1, TopicID: topic, Workflow: "ops"}
		if err := q.EnsureDialog(ctx, key); err != nil {
			t.Fatal(err)
		}
		d, err := q.LockDialog(ctx, db.LockDialogParams(key))
		if err != nil {
			t.Fatal(err)
		}
		s := State{Dialog: d, Session: Snapshot{Session: conversation.Session{ID: uuid.NewString(), Latest: conversation.Run{ID: uuid.NewString(), Status: "running"}}}}
		if err := s.Save(ctx, q); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.ID)
	}
	routes, err := config.NewRoutes(9, []config.Workflow{{ID: "ops", AllowedChatIDs: []int64{-1}}, {ID: "new", AllowedTopics: []config.Topic{{ChatID: -1, TopicID: 43}}}})
	if err != nil {
		t.Fatal(err)
	}
	x := &Executor{DB: pool, Routes: routes, Capacity: &Capacity{}}
	if err := Recover(ctx, pool, func(int64) *Executor { return x }); err != nil {
		t.Fatal(err)
	}
	ready, err := q.Ready(ctx)
	if err != nil || len(ready) != 2 {
		t.Fatal(ready, err)
	}
	if ok, _ := x.Capacity.reserve(100, "ops", 2); ok {
		t.Fatal("missed active slot")
	}
	x.Capacity.release(ids[0])
	if ok, _ := x.Capacity.reserve(100, "ops", 1); ok {
		t.Fatal("missed cancellation slot")
	}
	x.Capacity.release(ids[1])
	if ok, _ := x.Capacity.reserve(100, "ops", 1); !ok {
		t.Fatal("slot not released")
	}
	for i, id := range ids {
		d, err := q.LockDialogByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Load(d)
		if err != nil || (s.Cancel != nil) != (i == 1) || s.Active() != (i == 0) {
			t.Fatal(i, err)
		}
	}
}

func TestRecoverOldProgress(t *testing.T) {
	for _, tc := range []struct {
		status   string
		answered bool
		want     int
	}{{"completed", false, 1}, {"running", true, 1}, {"running", false, 2}} {
		ctx := t.Context()
		pool := database(t)
		q, s, _ := queuedPool(t, pool)
		s.Session.Latest = conversation.Run{ID: uuid.NewString(), Status: tc.status}
		s.Session.Answered = tc.answered
		if err := s.Save(ctx, q); err != nil {
			t.Fatal(err)
		}
		for _, final := range []bool{false, true} {
			if err := delivery.Stage(ctx, q, s.Dialog, delivery.Source{Kind: "message", ID: uuid.New()}, "test", final, 0); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(ctx, "UPDATE deliveries SET attempts=1 WHERE NOT is_final"); err != nil {
			t.Fatal(err)
		}
		routes, err := config.NewRoutes(9, []config.Workflow{{ID: "ops", AllowedChatIDs: []int64{-1}}})
		if err != nil {
			t.Fatal(err)
		}
		x := &Executor{DB: pool, Routes: routes, Capacity: &Capacity{}}
		if err := Recover(ctx, pool, func(int64) *Executor { return x }); err != nil {
			t.Fatal(err)
		}
		if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != tc.want || tc.want == 1 && !parts[0].IsFinal {
			t.Fatal(tc, parts, err)
		}
	}
}
