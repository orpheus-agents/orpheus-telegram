package dialog

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/agentbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/sandbox"

	"github.com/google/uuid"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	api "github.com/orpheus-agents/orpheus/client"
)

type post struct{ path, key, body string }

func TestAdmissionLoop(t *testing.T) {
	pool := database(t)
	ctx := t.Context()
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	p := testPolicy(t)
	flows := []config.Workflow{p.Workflow}
	inbox, err := NewInbox(pool, telego.User{ID: 99, IsBot: true, Username: "OpsBot"}, flows, c)
	if err != nil {
		t.Fatal(err)
	}
	add := func(id int, body string) {
		t.Helper()
		msg := &telego.Message{MessageID: id, Date: time.Now().Unix(), Chat: telego.Chat{ID: -1, Type: telego.ChatTypeGroup}, From: &telego.User{ID: 7}, Text: body}
		if body == "/new" {
			msg.Entities = []telego.MessageEntity{{Type: telego.EntityTypeBotCommand, Length: 4}}
		}
		if err := inbox.Accept(ctx, []telego.Update{{UpdateID: id, Message: msg}}, telegram.Cursor{Offset: int64(id) + 1, LastUpdate: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	sid, rid, mid := uuid.New(), uuid.New(), uuid.New()
	requests := make(chan post, 12)
	first := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("unexpected preflight", r.Method)
		}
		b, _ := io.ReadAll(r.Body)
		requests <- post{r.URL.Path, r.Header.Get("Idempotency-Key"), string(b)}
		if first {
			first = false
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			_, _ = fmt.Fprintf(w, `{"run_id":"%s","status":"cancelled"}`, rid)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprintf(w, `{"session_id":"%s","run_id":"%s","message_id":"%s"}`, sid, rid, mid)
	}))
	defer srv.Close()
	core, err := orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := config.NewRoutes(99, flows)
	if err != nil {
		t.Fatal(err)
	}
	x := Executor{DB: pool, Core: core, Catalog: c, Routes: routes, Policies: map[string]Policy{"ops": p}}
	add(41, "original")
	q := db.New(pool)
	ids, err := q.DueDialogs(ctx, 2)
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	id := ids[0]
	if _, err := x.Step(ctx, id); err == nil {
		t.Fatal("expected transient failure")
	}
	old := <-requests
	if old.key == "" || old.path != "/api/v1/sessions" {
		t.Fatal(old.path)
	}
	add(42, "followup")
	s, err := x.Step(ctx, id)
	if err != nil || s.Session.ID != sid.String() || s.ProcessedThrough != 1 || s.Submit != nil {
		t.Fatal(err)
	}
	if retried := <-requests; retried != old {
		t.Fatal("request changed")
	}
	s.Session.Latest.Status = "running"
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	s, err = x.Step(ctx, id)
	if err != nil || s.ProcessedThrough != 2 {
		t.Fatal(err)
	}
	if follow := <-requests; !strings.HasSuffix(follow.path, "/messages") || strings.Contains(follow.body, "original") || !strings.Contains(follow.body, "followup") {
		t.Fatal(follow.path)
	}
	row, err := q.LockDialogByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := Load(row)
	if err != nil || restored.Session.Anchor != 41 {
		t.Fatal(restored.Session.Anchor, err)
	}
	answer := &api.Message{ID: uuid.New(), RunID: rid, Role: api.Assistant, Kind: new(api.Answer), Text: "done"}
	if err := restored.Apply(ctx, q, p, c, sid.String(), orpheus.Event{ID: "1", Message: answer}); err != nil {
		t.Fatal(err)
	}
	if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != 1 || !parts[0].IsFinal || parts[0].ReplyTo == nil || *parts[0].ReplyTo != 41 {
		t.Fatal(parts, err)
	}
	add(43, "/new")
	s, err = x.Step(ctx, id)
	if err != nil || s.Cancel != nil || s.Session.ID != "" || s.Generation != 2 {
		t.Fatal(err)
	}
	if cancel := <-requests; !strings.HasSuffix(cancel.path, "/cancel") || len(requests) != 0 {
		t.Fatal(cancel.path)
	}
	add(44, "fresh")
	s, err = x.Step(ctx, id)
	if err != nil || s.ProcessedThrough != 1 {
		t.Fatal(err)
	}
	if fresh := <-requests; fresh.path != old.path || strings.Contains(fresh.body, "original") || fresh.key == old.key {
		t.Fatal(fresh.path)
	}
}

func TestDefinitiveConflict(t *testing.T) {
	for _, code := range []string{"idempotency_conflict", "unknown_service", "session_not_found", "token_limit_exceeded"} {
		t.Run(code, func(t *testing.T) {
			pool := database(t)
			ctx := t.Context()
			q := db.New(pool)
			p := testPolicy(t)
			t.Setenv("TELEGRAM_LANGUAGE", "en")
			c, err := localize.Load()
			if err != nil {
				t.Fatal(err)
			}
			flows := []config.Workflow{p.Workflow}
			in, err := NewInbox(pool, telego.User{ID: 99, Username: "OpsBot"}, flows, c)
			if err != nil {
				t.Fatal(err)
			}
			m := &telego.Message{MessageID: 1, Date: time.Now().Unix(), Chat: telego.Chat{ID: -1, Type: telego.ChatTypeGroup}, From: &telego.User{ID: 7}, Text: "check"}
			if err := in.Accept(ctx, []telego.Update{{UpdateID: 1, Message: m}}, telegram.Cursor{Offset: 2, LastUpdate: time.Now()}); err != nil {
				t.Fatal(err)
			}
			routes, err := config.NewRoutes(99, flows)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" {
					t.Error("unexpected reconciliation GET")
				}
				w.WriteHeader(http.StatusConflict)
				_, _ = fmt.Fprintf(w, `{"error":{"code":%q}}`, code)
			}))
			defer srv.Close()
			core, err := orpheus.New(srv.URL, "test")
			if err != nil {
				t.Fatal(err)
			}
			x := Executor{DB: pool, Core: core, Catalog: c, Routes: routes, Policies: map[string]Policy{"ops": p}}
			ids, err := q.DueDialogs(ctx, 2)
			if err != nil || len(ids) != 1 {
				t.Fatal(err)
			}
			if code == "token_limit_exceeded" || code == "session_not_found" {
				row, err := q.LockDialogByID(ctx, ids[0])
				if err != nil {
					t.Fatal(err)
				}
				s := State{Dialog: row, Session: Snapshot{ID: uuid.NewString(), Revision: p.Revision, MaxTokens: 1000, AllowMultipleRuns: true}}
				s.Session.Latest.Status = "completed"
				if code == "session_not_found" {
					s.Session.Latest.Status = "running"
					s.Session.Latest.ID = uuid.NewString()
				}
				if err := s.Save(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			s, err := x.Step(ctx, ids[0])
			if err != nil || s.Submit != nil {
				t.Fatal(err)
			}
			if code == "token_limit_exceeded" || code == "session_not_found" {
				if s.Active() || s.ProcessedThrough != 0 || s.Session.SandboxState != "unavailable" {
					t.Fatal("did not preserve input")
				}
			} else if s.ProcessedThrough != 1 {
				t.Fatal("kept rejected submission")
			}
		})
	}
}

func TestQueuedPermissionChange(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	p := testPolicy(t)
	p.Workflow.MessageBatchWindow = time.Second
	p.Workflow.AllowedUserIDs = []int64{7, 8}
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := NewInbox(pool, telego.User{ID: 99, Username: "OpsBot"}, []config.Workflow{p.Workflow}, c)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var page []telego.Update
	for i, user := range []int64{8, 7} {
		m := &telego.Message{MessageID: i + 1, Date: now.Add(-time.Minute).Unix(), Chat: telego.Chat{ID: -1, Type: telego.ChatTypeGroup}, From: &telego.User{ID: user}, Text: fmt.Sprintf("request-%d", user)}
		if user == 8 {
			m.Text += strings.Repeat("x", 3500)
		}
		page = append(page, telego.Update{UpdateID: i + 1, Message: m})
	}
	if err := in.Accept(ctx, page, telegram.Cursor{Offset: 3, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	p.Workflow.AllowedUserIDs = []int64{7}
	routes, err := config.NewRoutes(99, []config.Workflow{p.Workflow})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "request-8") || !strings.Contains(string(body), "request-7") {
			t.Error("wrong queued input")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprintf(w, `{"session_id":"%s","run_id":"%s","message_id":"%s"}`, uuid.New(), uuid.New(), uuid.New())
	}))
	defer srv.Close()
	core, err := orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	x := Executor{DB: pool, Core: core, Catalog: c, Routes: routes, Policies: map[string]Policy{"ops": p}}
	q := db.New(pool)
	for range 2 {
		ids, err := q.DueDialogs(ctx, 2)
		if err != nil || len(ids) != 1 {
			t.Fatal(ids, err)
		}
		s, err := x.Step(ctx, ids[0])
		if err != nil {
			t.Fatal(err)
		}
		if s.Session.ID != "" {
			return
		}
	}
	t.Fatal("authorized request was lost")
}

func dispatchFixture(t *testing.T) (*Executor, State) {
	t.Helper()
	pool := database(t)
	q, s, c := queuedPool(t, pool)
	p := testPolicy(t)
	routes, err := config.NewRoutes(9, []config.Workflow{p.Workflow})
	if err != nil {
		t.Fatal(err)
	}
	x := &Executor{DB: pool, Catalog: c, Routes: routes, Policies: map[string]Policy{"ops": p}, Capacity: &Capacity{}}
	if err := s.Save(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	return x, s
}

func TestRollbackReleasesSlot(t *testing.T) {
	ctx := t.Context()
	x, s := dispatchFixture(t)
	if _, err := x.DB.Exec(ctx, "ALTER TABLE dialogs ADD CONSTRAINT force_rollback CHECK(pending_operation IS NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Step(ctx, s.ID); err == nil || !strings.Contains(err.Error(), "force_rollback") {
		t.Fatal(err)
	}
	if ok, _ := x.Capacity.reserve(s.ID+1, "ops", 1); !ok {
		t.Fatal("slot leaked on rollback")
	}
}

func clarification(x *Executor, s *State) {
	sid, rid := uuid.New(), uuid.New()
	s.Session.ID = sid.String()
	s.Session.Latest = conversation.Run{ID: rid.String(), Status: "running"}
	s.Submit = &Submission{Operation: orpheus.Operation{Key: uuid.New(), SessionID: sid, RunID: rid}, Batch: conversation.Batch{First: 1, Through: 1}, Revision: x.Policies["ops"].Revision, Started: true}
}

type stopImport struct{ stop func() }

func (f stopImport) Import(context.Context, agentbox.Target, sandbox.Manifest, sandbox.Download) error {
	f.stop()
	return nil
}

func TestResetDuringImport(t *testing.T) {
	ctx := t.Context()
	x, s := dispatchFixture(t)
	clarification(x, &s)
	s.Submit.Import = &sandbox.Manifest{}
	if err := s.Save(ctx, db.New(x.DB)); err != nil {
		t.Fatal(err)
	}
	x.Telegram = &telegram.Client{}
	stopped := false
	x.Box = stopImport{func() {
		_, err := x.locked(ctx, s.ID, func(q *db.Queries, current *State) error {
			_, e := current.Stop(ctx, q, true, time.Now())
			return e
		})
		if err != nil {
			t.Fatal(err)
		}
		stopped = true
	}}
	// No client is installed. A POST after the reset would panic.
	if _, err := x.Step(ctx, s.ID); err != nil || !stopped {
		t.Fatal(err)
	}
}

func TestTerminalDuringLookup(t *testing.T) {
	ctx := t.Context()
	x, s := dispatchFixture(t)
	clarification(x, &s)
	if err := s.Save(ctx, db.New(x.DB)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := x.locked(ctx, s.ID, func(_ *db.Queries, current *State) error {
			current.Session.Latest.Status = "completed"
			return nil
		})
		if err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"items":[],"next_cursor":null}`)
	}))
	defer srv.Close()
	var err error
	x.Core, err = orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	got, err := x.reconcile(ctx, s)
	if err != nil || got.Session.Latest.Status != "completed" || got.Submit != nil {
		t.Fatal(got.Session, err)
	}
}

func TestLateAcceptanceAfterRevisionChange(t *testing.T) {
	ctx := t.Context()
	x, s := dispatchFixture(t)
	p := x.Policies["ops"]
	p.Workflow.Voice = config.Voice{Mode: "addressed", ShowTranscription: true}
	x.Policies["ops"] = p
	if _, err := x.DB.Exec(ctx, "UPDATE messages SET voice_seconds=5 WHERE seq=1"); err != nil {
		t.Fatal(err)
	}
	sid, rid, key := uuid.New(), uuid.New(), uuid.New()
	s.Submit = &Submission{Operation: orpheus.Operation{Key: key, ExternalKey: "old"}, Batch: conversation.Batch{First: 1, Through: 1}, Revision: "old", Started: true}
	if err := s.Save(ctx, db.New(x.DB)); err != nil {
		t.Fatal(err)
	}
	first := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("replayed after revision change")
		}
		if first {
			first = false
			_, _ = io.WriteString(w, `{"items":[],"next_cursor":null}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"items":[{"id":"%s","session_id":"%s","input_fingerprint":"%s","status":"running"}],"next_cursor":null}`, rid, sid, key)
	}))
	defer srv.Close()
	var err error
	x.Core, err = orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	got, err := x.Step(ctx, s.ID)
	if err != nil || got.Submit == nil || got.Submit.Operation.Key != key {
		t.Fatal(err)
	}
	got, err = x.Step(ctx, s.ID)
	if err != nil || got.Session.ID != sid.String() || got.Submit != nil || len(got.Display) != 1 || got.Display[0] != (Transcript{ID: 1, Seconds: 5, Text: "text"}) {
		t.Fatal(err)
	}
}
