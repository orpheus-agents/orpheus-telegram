package dialog

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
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
		if _, err := inbox.Accept(ctx, []telego.Update{{UpdateID: id, Message: msg}}, telegram.Cursor{Offset: int64(id) + 1, LastUpdate: time.Now()}); err != nil {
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
	add(1, "original")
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
	add(2, "followup")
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
	add(3, "/new")
	s, err = x.Step(ctx, id)
	if err != nil || s.Cancel != nil || s.Session.ID != "" || s.Generation != 2 {
		t.Fatal(err)
	}
	if cancel := <-requests; !strings.HasSuffix(cancel.path, "/cancel") || len(requests) != 0 {
		t.Fatal(cancel.path)
	}
	add(4, "fresh")
	s, err = x.Step(ctx, id)
	if err != nil || s.ProcessedThrough != 1 {
		t.Fatal(err)
	}
	if fresh := <-requests; fresh.path != old.path || strings.Contains(fresh.body, "original") || fresh.key == old.key {
		t.Fatal(fresh.path)
	}
}

func TestDefinitiveConflict(t *testing.T) {
	for _, code := range []string{"idempotency_conflict", "unknown_service", "token_limit_exceeded"} {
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
			if _, err := in.Accept(ctx, []telego.Update{{UpdateID: 1, Message: m}}, telegram.Cursor{Offset: 2, LastUpdate: time.Now()}); err != nil {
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
			if code == "token_limit_exceeded" {
				row, err := q.LockDialogByID(ctx, ids[0])
				if err != nil {
					t.Fatal(err)
				}
				s := State{Dialog: row, Session: Snapshot{ID: uuid.NewString(), Revision: p.Revision, MaxTokens: 1000, AllowMultipleRuns: true}}
				s.Session.Latest.Status = "completed"
				if err := s.Save(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			s, err := x.Step(ctx, ids[0])
			if err != nil || s.Submit != nil {
				t.Fatal(err)
			}
			if code == "token_limit_exceeded" {
				if s.ProcessedThrough != 0 || s.Session.SandboxState != "unavailable" {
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
		page = append(page, telego.Update{UpdateID: i + 1, Message: m})
	}
	if _, err := in.Accept(ctx, page, telegram.Cursor{Offset: 3, LastUpdate: now}); err != nil {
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
