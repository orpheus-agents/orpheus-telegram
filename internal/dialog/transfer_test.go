package dialog

import (
	"bytes"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	api "github.com/orpheus-agents/orpheus/client"
)

func TestTransferAfterRestart(t *testing.T) {
	for _, status := range []api.MessageDeliveryStatus{api.MessageDeliveryStatusRejected, api.MessageDeliveryStatusDelivered, api.MessageDeliveryStatusUncertain} {
		t.Run(string(status), func(t *testing.T) {
			q, s, c := queued(t)
			p := testPolicy(t)
			ctx := t.Context()
			sid, rid, mid := uuid.New(), uuid.New(), uuid.New()
			s.Session = Snapshot{ID: sid.String(), Revision: p.Revision, AllowMultipleRuns: true, MaxTokens: 1000, Latest: conversation.Run{ID: rid.String(), Status: "running"}, Target: config.TagTarget{Profile: "default", SandboxTemplate: "linux"}}
			s.ProcessedThrough = 3
			f := followUp{From: 2, Batch: conversation.Batch{First: 3, Through: 3}, MessageID: mid.String(), RunID: rid.String()}
			if err := s.track(ctx, q, 2, &f); err != nil {
				t.Fatal(err)
			}
			if err := s.Apply(ctx, q, p, c, sid.String(), orpheus.Event{ID: "1", Message: &api.Message{ID: mid, RunID: rid, Role: api.User, DeliveryStatus: &status, Error: &api.Error{Code: "run_finished_before_delivery"}}}); err != nil {
				t.Fatal(err)
			}
			done := orpheus.Event{ID: "2", Run: &api.Run{ID: rid, Status: api.RunStatusCompleted}}
			if err := s.Apply(ctx, q, p, c, sid.String(), done); err != nil {
				t.Fatal(err)
			}
			restart := func() {
				t.Helper()
				row, err := q.LockDialogByID(ctx, s.ID)
				if err != nil {
					t.Fatal(err)
				}
				s, err = Load(row)
				if err != nil {
					t.Fatal(err)
				}
			}
			restart()
			if err := s.Apply(ctx, q, p, c, sid.String(), done); err != nil {
				t.Fatal(err)
			}
			if status == api.MessageDeliveryStatusUncertain {
				if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.verify == nil || s.Submit != nil {
					t.Fatal(err)
				}
				return
			}
			if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil {
				t.Fatal(err)
			}
			if status != api.MessageDeliveryStatusRejected {
				if s.Submit.Batch.First != 4 || s.Submit.Transfer {
					t.Fatal(s.Submit.Batch)
				}
				return
			}
			if !s.Submit.Transfer || s.Submit.Batch.First != 3 || s.Submit.From != 2 {
				t.Fatal(s.Submit.Batch)
			}
			var next api.CreateRun
			body := s.Submit.Operation.Body
			if err := json.Unmarshal(body, &next); err != nil || len(next.Messages) != 2 ||
				!strings.HasPrefix(next.Messages[0].Text, "---\nrole: discussion\n") ||
				!strings.HasPrefix(next.Messages[1].Text, "---\nrole: request\n") {
				t.Fatal(next.Messages, err)
			}
			key := s.Submit.Operation.Key
			if err := s.Save(ctx, q); err != nil {
				t.Fatal(err)
			}
			restart()
			if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit.Operation.Key != key || !bytes.Equal(body, s.Submit.Operation.Body) {
				t.Fatal(err)
			}
			if err := s.Accepted(ctx, q, key, api.Accepted{SessionID: sid, RunID: uuid.New(), MessageID: uuid.New()}); err != nil {
				t.Fatal(err)
			}
			if list, err := s.pending(ctx, q); err != nil || len(list) != 0 || s.ProcessedThrough != 3 {
				t.Fatal(list, err)
			}
		})
	}
}

func TestLateRejectionAfterCompletion(t *testing.T) {
	q, s, c := queued(t)
	p := testPolicy(t)
	ctx := t.Context()
	sid, rid, mid := uuid.New(), uuid.New(), uuid.New()
	s.Session = Snapshot{ID: sid.String(), Revision: p.Revision, AllowMultipleRuns: true, MaxTokens: 1000, Latest: conversation.Run{ID: rid.String(), Status: "running"}}
	s.ProcessedThrough = 3
	f := followUp{From: 2, Key: uuid.New(), Batch: conversation.Batch{First: 3, Through: 3}, MessageID: mid.String(), RunID: rid.String()}
	if err := s.track(ctx, q, 2, &f); err != nil {
		t.Fatal(err)
	}
	apply := func(e orpheus.Event) {
		t.Helper()
		if err := s.Apply(ctx, q, p, c, sid.String(), e); err != nil {
			t.Fatal(err)
		}
	}
	msg := &api.Message{ID: mid, RunID: rid, Role: api.User, DeliveryStatus: new(api.MessageDeliveryStatusUncertain)}
	apply(orpheus.Event{ID: "1", Message: msg})
	apply(orpheus.Event{ID: "2", Run: &api.Run{ID: rid, Status: api.RunStatusCompleted}})
	row, err := q.LockDialogByID(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	s, err = Load(row)
	if err != nil {
		t.Fatal(err)
	}
	s.Session.Latest = conversation.Run{ID: uuid.NewString(), Status: "running"}
	s.NextActionAt = nil
	msg.DeliveryStatus = new(api.MessageDeliveryStatusRejected)
	msg.Error = &api.Error{Code: "run_finished_before_delivery"}
	apply(orpheus.Event{ID: "3", Message: msg})
	if s.NextActionAt == nil {
		t.Fatal("did not wake planner")
	}
	if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil || !s.Submit.Transfer || s.Submit.Batch.First != 3 {
		t.Fatal(err, s.Submit)
	}
	if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != 0 {
		t.Fatal(parts, err)
	}
}
