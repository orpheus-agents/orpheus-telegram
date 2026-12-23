package dialog

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

func TestEventCommit(t *testing.T) {
	ctx := t.Context()
	q, s, c := queued(t)
	p := testPolicy(t)
	sid, rid := uuid.New(), uuid.New()
	s.Session.Session = conversation.Session{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "accepted"}}
	apply := func(e orpheus.Event) {
		t.Helper()
		if err := s.Apply(ctx, q, p, c, sid.String(), e); err != nil {
			t.Fatal(err)
		}
		row, err := q.LockDialogByID(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		s, err = Load(row)
		if err != nil {
			t.Fatal(err)
		}
	}
	s.Session.Anchor = 44
	msg := &api.Message{ID: uuid.New(), RunID: rid, Role: api.Assistant, Kind: new(api.Progress), Text: "working"}
	e := orpheus.Event{ID: "1", Message: msg}
	s.Submit = &Submission{}
	if err := s.Apply(ctx, q, p, c, sid.String(), e); !errors.Is(err, ErrReconnect) {
		t.Fatal(err)
	}
	s.Submit = nil
	apply(e)
	p.Workflow.SendCommentary = true
	msg.Text = "  \n"
	apply(orpheus.Event{ID: "2", Message: msg})
	msg.Text = "working"
	apply(orpheus.Event{ID: "3", Message: msg})
	parts, err := q.DueParts(ctx, 10)
	if err != nil || len(parts) != 1 || parts[0].IsFinal {
		t.Fatal(parts, err)
	}
	p0 := parts[0]
	if err := q.AttemptPart(ctx, db.AttemptPartParams{BotID: p0.BotID, Kind: p0.Kind, SourceID: p0.SourceID, Part: p0.Part, RetryAt: new(time.Now().Add(time.Hour))}); err != nil {
		t.Fatal(err)
	}
	// Same message ID, now projected as a final answer.
	msg.Kind = new(api.Answer)
	msg.Text = "done\x00"
	apply(orpheus.Event{ID: "4", Message: msg})
	if _, err := q.LockPart(ctx, db.LockPartParams{BotID: p0.BotID, Kind: p0.Kind, SourceID: p0.SourceID, Part: p0.Part}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("comment retry survived answer", err)
	}
	if due, err := q.DueParts(ctx, 10); err != nil || len(due) != 1 || !due[0].IsFinal {
		t.Fatal(due, err)
	}
	apply(orpheus.Event{ID: "5", Run: &api.Run{ID: rid, Status: api.RunStatusCompleted, FinalMessage: msg, Usage: api.Usage{TotalTokens: 42}}})
	apply(e)
	if s.Active() || s.Session.TotalTokens != 42 || *s.EventCursor != "5" {
		t.Fatal(s)
	}
	parts, err = q.DueParts(ctx, 10)
	if err != nil || len(parts) != 1 || !parts[0].IsFinal || parts[0].Body != "done�" || !parts[0].RunID.Valid || parts[0].RunID.Bytes != rid || parts[0].ReplyTo == nil || *parts[0].ReplyTo != 44 {
		t.Fatal(parts)
	}
	if _, err := s.Stop(ctx, q, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, q, p, c, sid.String(), e); !errors.Is(err, ErrReconnect) {
		t.Fatal(err)
	}
	parts, err = q.DueParts(ctx, 10)
	if err != nil || len(parts) != 0 {
		t.Fatal(parts, err)
	}
}

func TestFailedRunNoticeOnce(t *testing.T) {
	q, s, c := queued(t)
	p := testPolicy(t)
	sid, rid := uuid.New(), uuid.New()
	s.Session.Session = conversation.Session{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}
	for _, id := range []string{"1", "1", "2"} {
		if err := s.Apply(t.Context(), q, p, c, sid.String(), orpheus.Event{ID: id, Run: &api.Run{ID: rid, Status: api.RunStatusFailed}}); err != nil {
			t.Fatal(err)
		}
	}
	parts, err := q.DueParts(t.Context(), 10)
	if err != nil || len(parts) != 1 || parts[0].Kind != "run_status" {
		t.Fatal(parts, err)
	}
}

func TestPendingCommentsExpire(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx := t.Context()
		q, s, c := queued(t)
		p := testPolicy(t)
		p.Workflow.SendCommentary = true
		sid, rid := uuid.New(), uuid.New()
		s.Session.Session = conversation.Session{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "accepted"}}
		progress := func(seq string) {
			m := &api.Message{ID: uuid.New(), RunID: rid, Role: api.Assistant, Kind: new(api.Progress), Text: "working"}
			if err := s.Apply(ctx, q, p, c, sid.String(), orpheus.Event{ID: seq, Message: m}); err != nil {
				t.Fatal(err)
			}
		}
		progress("1")
		if stop {
			if _, err := s.Stop(ctx, q, false, time.Now()); err != nil {
				t.Fatal(err)
			}
		} else if err := s.runEvent(ctx, q, c, &api.Run{ID: rid, Status: api.RunStatusCompleted}); err != nil {
			t.Fatal(err)
		}
		progress("2")
		if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != 0 {
			t.Fatal(parts, err)
		}
	}
}

func TestCancellationNotices(t *testing.T) {
	for _, tc := range []struct {
		name, lang string
		reason     *api.RunStopReason
		want       string
	}{
		{"timeout", "en", new(api.RunTimeout), "The run timed out."},
		{"timeout_ru", "ru", new(api.RunTimeout), "Время на выполнение запроса истекло."},
		{"request", "en", new(api.UserRequest), "The run was stopped on request."},
		{"request_ru", "ru", new(api.UserRequest), "Выполнение остановлено по запросу."},
		{"missing", "ru", nil, "Выполнение отменено."},
		{"unknown", "en", new(api.RunStopReason("future")), "The run was cancelled."},
		{"tokens", "en", new(api.TokenLimit), "The session reached its token limit. Your next request will start a new session."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			q, s, _ := queued(t)
			p := testPolicy(t)
			t.Setenv("TELEGRAM_LANGUAGE", tc.lang)
			c, err := localize.Load()
			if err != nil {
				t.Fatal(err)
			}
			sid, rid := uuid.New(), uuid.New()
			s.Session.Session = conversation.Session{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}
			run := &api.Run{ID: rid, Status: api.RunStatusCancelling, StopReason: tc.reason}
			if err := s.Apply(ctx, q, p, c, sid.String(), orpheus.Event{ID: "1", Run: run}); err != nil {
				t.Fatal(err)
			}
			if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != 0 {
				t.Fatal(parts, err)
			}
			run.Status = api.RunStatusCancelled
			for _, id := range []string{"2", "2", "3"} {
				if err := s.Apply(ctx, q, p, c, sid.String(), orpheus.Event{ID: id, Run: run}); err != nil {
					t.Fatal(err)
				}
				row, err := q.LockDialogByID(ctx, s.ID)
				if err != nil {
					t.Fatal(err)
				}
				s, err = Load(row)
				if err != nil {
					t.Fatal(err)
				}
			}
			parts, err := q.DueParts(ctx, 10)
			if err != nil || len(parts) != 1 || parts[0].Kind != "run_status" || parts[0].Body != tc.want || parts[0].RunID.Bytes != rid {
				t.Fatal(parts, err)
			}
		})
	}
}

func TestStopAcknowledgedOnce(t *testing.T) {
	for _, first := range []string{"response", "event", "reset"} {
		t.Run(first, func(t *testing.T) {
			ctx := t.Context()
			q, s, c := queued(t)
			p := testPolicy(t)
			sid, rid := uuid.New(), uuid.New()
			s.Session.Session = conversation.Session{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}
			if _, err := s.Stop(ctx, q, first == "reset", time.Now()); err != nil || s.Cancel == nil {
				t.Fatal(err)
			}
			if first == "response" {
				if err := s.finishCancellation(ctx, q, c, *s.Cancel, nil, &api.Run{ID: rid, Status: api.RunStatusCancelled, StopReason: new(api.UserRequest)}); err != nil {
					t.Fatal(err)
				}
			}
			for _, ev := range []orpheus.Event{
				{ID: "1", Run: &api.Run{ID: rid, Status: api.RunStatusCancelling}},
				{ID: "2", Run: &api.Run{ID: rid, Status: api.RunStatusCancelled, StopReason: new(api.UserRequest)}},
				{ID: "3", Run: &api.Run{ID: rid, Status: api.RunStatusCancelled, StopReason: new(api.UserRequest)}},
			} {
				err := s.Apply(ctx, q, p, c, sid.String(), ev)
				if first == "reset" && !errors.Is(err, ErrReconnect) || first != "reset" && err != nil {
					t.Fatal(err)
				}
			}
			if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != 0 || s.Active() {
				t.Fatal(parts, err)
			}
		})
	}
}
