package dialog

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

func TestRecoverLateDelivery(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	q := db.New(pool)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"}); err != nil {
		t.Fatal(err)
	}
	row, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	sid, rid, mid, key := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	s := State{Dialog: row, Session: Snapshot{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "completed"}}}
	s.LastSeq, s.ProcessedThrough = 1, 1
	_, err = pool.Exec(ctx, "INSERT INTO messages(dialog_id,seq,telegram_message_id,sent_at,body) VALUES($1,1,1,now(),'follow-up')", row.ID)
	if err != nil {
		t.Fatal(err)
	}
	f := followUp{Completed: true, Key: key, From: 1, Batch: conversation.Batch{First: 1, Through: 1}, MessageID: mid.String(), RunID: rid.String()}
	if err := s.track(ctx, q, 1, &f); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Query().Get("message_external_key") != key.String() {
			t.Error(r.Method, r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"items":[{"message":{"id":"%s","session_id":"%s","run_id":"%s","external_key":"%s","role":"user","delivery_status":"rejected","error":{"code":"run_finished_before_delivery"}}}],"next_cursor":null}`, mid, sid, rid, key)
	}))
	defer srv.Close()
	core, err := orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	routes, err := config.NewRoutes(9, []config.Workflow{testPolicy(t).Workflow})
	if err != nil {
		t.Fatal(err)
	}
	x := Executor{DB: pool, Core: core, Catalog: c, Routes: routes, Policies: map[string]Policy{"ops": testPolicy(t)}}
	if _, err := x.Step(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	pending, err := s.pending(ctx, q)
	if err != nil || len(pending) != 1 || !pending[0].Ready {
		t.Fatal(err, pending)
	}
}
