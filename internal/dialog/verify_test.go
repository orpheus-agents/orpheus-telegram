package dialog

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

func TestRecoverLateDelivery(t *testing.T) {
	for _, code := range []string{"rejected", "session_not_found", "run_not_found", "temporary"} {
		t.Run(code, func(t *testing.T) {
			ctx := t.Context()
			x, s := dispatchFixture(t)
			q := db.New(x.DB)
			sid, rid, mid, key := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			s.Session = Snapshot{ID: sid.String(), Revision: "old", Latest: conversation.Run{ID: rid.String(), Status: "running"}}
			s.Submit = &Submission{Operation: orpheus.Operation{Key: key, SessionID: sid, RunID: rid}, From: 2, Batch: conversation.Batch{First: 3, Through: 3}}
			if err := s.Accepted(ctx, q, key, api.Accepted{SessionID: sid, RunID: rid, MessageID: mid}); err != nil {
				t.Fatal(err)
			}
			if err := s.runEvent(ctx, q, x.Catalog, &api.Run{ID: rid, Status: api.RunStatusCompleted}); err != nil {
				t.Fatal(err)
			}
			p := x.Policies[s.Workflow]
			if code == "rejected" {
				// An earlier transfer already rotated the dialog to a replacement session.
				first := followUp{SessionID: sid, Key: uuid.New(), Ready: true, From: 1, Batch: conversation.Batch{First: 1, Through: 1}, MessageID: uuid.NewString(), RunID: rid.String()}
				if err := s.track(ctx, q, 1, &first); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil || !s.Submit.Transfer || s.Submit.Operation.SessionID != uuid.Nil {
					t.Fatal("expected new session", err)
				}
				if err := s.Accepted(ctx, q, s.Submit.Operation.Key, api.Accepted{SessionID: uuid.New(), RunID: uuid.New(), MessageID: uuid.New()}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Save(ctx, q); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || !strings.Contains(r.URL.Path, sid.String()) || r.URL.Query().Get("run_id") != rid.String() || r.URL.Query().Get("message_external_key") != key.String() {
					t.Error(r.Method, r.URL)
				}
				if code != "rejected" {
					if code == "temporary" {
						w.WriteHeader(503)
					} else {
						w.WriteHeader(404)
					}
					_, _ = fmt.Fprintf(w, `{"error":{"code":"%s"}}`, code)
					return
				}
				_, _ = fmt.Fprintf(w, `{"items":[{"message":{"id":"%s","session_id":"%s","run_id":"%s","external_key":"%s","role":"user","delivery_status":"rejected","error":{"code":"run_finished_before_delivery"}}}],"next_cursor":null}`, mid, sid, rid, key)
			}))
			defer srv.Close()
			var err error
			x.Core, err = orpheus.New(srv.URL, "test")
			if err != nil {
				t.Fatal(err)
			}
			got, err := x.Step(ctx, s.ID)
			if (err != nil) != (code == "temporary") {
				t.Fatal(err)
			}
			pending, err := s.pending(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			switch code {
			case "temporary", "rejected":
				if len(pending) != 1 || pending[0].Ready != (code == "rejected") || pending[0].SessionID != sid {
					t.Fatal(pending)
				}
			default:
				if len(pending) != 0 || got.NextActionAt == nil || got.Session.SandboxState != "unavailable" {
					t.Fatal(pending)
				}
				if _, err := got.Plan(ctx, q, p, time.Now()); err != nil || got.Submit == nil || got.Submit.Batch.First != 4 || got.Submit.Transfer {
					t.Fatal("new input blocked", err)
				}
			}
		})
	}
}
