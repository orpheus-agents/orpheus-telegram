package orpheus

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	api "github.com/orpheus-agents/orpheus/client"
)

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/prefix", "token")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAdmission(t *testing.T) {
	t.Run("separate services", func(t *testing.T) { testAdmission(t, []string{"git"}) })
	t.Run("shared file service", func(t *testing.T) { testAdmission(t, []string{"git", "telegram"}) })
}

func testAdmission(t *testing.T, services []string) {
	sid, rid, mid := uuid.New(), uuid.New(), uuid.New()
	w := config.Workflow{ID: "ops", Services: services, EnvFrom: []string{"CI"}, Instructions: "check", Files: config.Files{Service: "telegram"}, HookTimeoutSeconds: 30, RunTimeoutSeconds: 600, MaxSessionTokens: 1000}
	input := Input{Target: config.TagTarget{Profile: "quick", SandboxTemplate: "linux"}, ExternalKey: "bot/chat/topic/gen", Messages: []string{"context", "request"}, BeforeRun: "prepare", FileManifest: "{}"}
	path := "/prefix/api/v1/sessions"
	for _, phase := range []string{"session", "run", "clarification"} {
		switch phase {
		case "run":
			input.SessionID = sid
			path += "/" + sid.String() + "/runs"
		case "clarification":
			input.RunID = rid
			input.Messages = []string{"more"}
			path += "/" + rid.String() + "/messages"
		}
		op, err := Prepare(w, input, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		key := op.Key.String()
		switch phase {
		case "session":
			var s api.CreateSession
			if err := json.Unmarshal(op.Body, &s); err != nil {
				t.Fatal(err)
			}
			if !*s.AllowMultipleRuns || *s.InputFingerprint != key || *s.ExternalKey != input.ExternalKey || *s.Namespace != "telegram/ops" || !slices.Equal(*s.Services, []string{"telegram"}) || (*s.Env)["ORPHEUS_TELEGRAM_REQUEST"] != "{}" {
				t.Fatal(string(op.Body))
			}
			cfg := s.Configuration
			if cfg.Agent.Profile != "quick" || *cfg.Agent.Instructions != "check" || cfg.Sandbox.Template != "linux" || !slices.Equal(*cfg.Sandbox.Services, w.Services) || !slices.Equal(*cfg.Sandbox.EnvFrom, w.EnvFrom) || *cfg.Hooks.BeforeRun != "prepare" || *cfg.Limits.MaxSessionTokens != 1000 {
				t.Fatal(string(op.Body))
			}
		case "run":
			var r api.CreateRun
			if err := json.Unmarshal(op.Body, &r); err != nil || *r.InputFingerprint != key || !slices.Equal(*r.Services, []string{"telegram"}) || r.Messages[1].Text != "request" {
				t.Fatal(err, string(op.Body))
			}
		case "clarification":
			var m api.SendMessage
			if err := json.Unmarshal(op.Body, &m); err != nil || *m.Messages[0].ExternalKey != key {
				t.Fatal(err, string(op.Body))
			}
		}
		persisted, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		var restored Operation
		if err := json.Unmarshal(persisted, &restored); err != nil {
			t.Fatal(err)
		}
		if phase == "session" && (restored.Namespace == nil || *restored.Namespace != "telegram/ops") {
			t.Fatal("lost operation namespace")
		}
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Idempotency-Key") != key {
				t.Error("wrong request", r.Method, r.URL.Path)
			}
			data, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(data, op.Body) {
				t.Error("body changed", err)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"session_id":"%s","run_id":"%s","message_id":"%s"}`, sid, rid, mid)
		})
		for _, req := range []Operation{op, restored} {
			accepted, err := c.Submit(t.Context(), req)
			if err != nil || accepted.MessageID != mid {
				t.Fatal(phase, accepted, err)
			}
		}
	}
	if _, err := Prepare(w, input, 1); err == nil {
		t.Fatal("missing byte limit")
	}
	input.Messages = []string{"1", "2"}
	if _, err := Prepare(w, input, 1000); err == nil {
		t.Fatal("split clarification")
	}
}

func TestHTTPFailures(t *testing.T) {
	if _, err := New("https://user:pass@example.org", "token"); err == nil {
		t.Fatal("accepted credentials in URL")
	}
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		_, _ = io.WriteString(w, `{"error":{"code":"run_not_cancellable","message":"secret"}}`)
	})
	_, err := c.Cancel(t.Context(), uuid.New(), uuid.New())
	if e, ok := errors.AsType[*Error](err); !ok || e.Status != 409 || e.Code != "run_not_cancellable" || strings.Contains(e.Error(), "secret") {
		t.Fatal(err)
	}
	op := Operation{Key: uuid.New(), SessionID: uuid.New(), Body: []byte("{}")}
	for _, raw := range []string{"", "{}", `{"session_id":"` + uuid.NewString() + `","run_id":"` + uuid.NewString() + `","message_id":"` + uuid.NewString() + `"}`} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, raw)
		})
		if _, err := c.Submit(t.Context(), op); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func TestFileServiceIsHookOnlyByDefault(t *testing.T) {
	w := config.Workflow{Files: config.Files{Service: "telegram"}}
	in := Input{Target: config.TagTarget{Profile: "ops", SandboxTemplate: "linux"}, ExternalKey: "key", Messages: []string{"hi"}, BeforeRun: "run", FileManifest: "{}"}
	op, err := Prepare(w, in, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var s api.CreateSession
	if err := json.Unmarshal(op.Body, &s); err != nil {
		t.Fatal(err)
	}
	if s.Configuration.Sandbox.Services != nil || s.Services == nil || !slices.Equal(*s.Services, []string{"telegram"}) {
		t.Fatal(string(op.Body))
	}
}

func TestNoImplicitReplay(t *testing.T) {
	op := Operation{Key: uuid.New(), Body: []byte("{}")}
	var calls atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil || r.ContentLength != 2 {
			t.Error("wrong body", err)
		}
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusOK)
		case 2:
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		default:
			w.WriteHeader(http.StatusAccepted)
		}
		_, _ = fmt.Fprintf(w, `{"session_id":"%s","run_id":"%s","message_id":"%s"}`, op.Key, op.Key, op.Key)
	})
	for i := 1; i <= 3; i++ {
		_, err := c.Submit(t.Context(), op)
		if (err == nil) != (i == 3) || int(calls.Load()) != i {
			t.Fatalf("submit %d: calls %d, err %v", i, calls.Load(), err)
		}
	}
}
