package agentbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	sdk "github.com/abox-dev/sdk/packages/go-sdk"

	"github.com/orpheus-agents/orpheus-telegram/internal/sandbox"
)

func TestNoImportAfterRun(t *testing.T) {
	t.Setenv("AGENTBOX_API_KEY", "")
	if a, err := Open(); err != nil || a != nil {
		t.Fatal("expected deferred import")
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != "/sandboxes/box" {
			t.Errorf("unexpected sandbox access %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"sandboxID":"box","state":"running"}`)
	}))
	defer server.Close()
	t.Setenv("AGENTBOX_API_KEY", "test")
	t.Setenv("AGENTBOX_API_URL", server.URL)
	a, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		checks := 0
		target := Target{ID: "box", Workspace: "/workspace", Check: func(context.Context) (bool, error) { checks++; return checks <= i, nil }}
		if err := a.Import(t.Context(), target, sandbox.Manifest{Timeout: 10}, nil); !errors.Is(err, ErrInactive) {
			t.Fatal(err)
		}
		if int(calls.Load()) != i {
			t.Fatal(calls.Load())
		}
	}
}

func TestUnavailableSandbox(t *testing.T) {
	for _, status := range []int{404, 200} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/sandboxes/box" {
				t.Errorf("unexpected access %s", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"sandboxID":"box","state":"paused"}`)
		}))
		t.Setenv("AGENTBOX_API_KEY", "test")
		t.Setenv("AGENTBOX_API_URL", server.URL)
		a, err := Open()
		if err != nil {
			t.Fatal(err)
		}
		target := Target{ID: "box", Workspace: "/workspace", Check: func(context.Context) (bool, error) { return true, nil }}
		err = a.Import(t.Context(), target, sandbox.Manifest{Timeout: 10, Files: []sandbox.Attachment{{FileID: "file"}}}, nil)
		server.Close()
		if !errors.Is(err, ErrInactive) {
			t.Fatal(status, err)
		}
	}
}

type fakeCommand struct {
	written int
	killed  bool
}

func (f *fakeCommand) Write(_ context.Context, b []byte) (int, error) {
	f.written += len(b)
	return len(b), nil
}
func (f *fakeCommand) CloseStdin(context.Context) error { return nil }
func (f *fakeCommand) Wait(context.Context) (sdk.CommandResult, error) {
	return sdk.CommandResult{}, nil
}
func (f *fakeCommand) Kill(context.Context) error { f.killed = true; return nil }

func TestImportConfirmation(t *testing.T) {
	for _, tc := range []string{"lost", "no receipt", "confirmed"} {
		active := true
		target := Target{ID: "box", Workspace: "/workspace", Check: func(context.Context) (bool, error) { return active, nil }}
		h := &fakeCommand{}
		var ack receipt
		if tc == "confirmed" {
			ack.record([]byte("O"))
			ack.record([]byte("K\n"))
		}
		m := sandbox.Manifest{Limit: 2, Files: []sandbox.Attachment{{Limit: 2}}}
		err := target.transfer(t.Context(), h, m, func(context.Context, string, int64, int64) ([]byte, error) {
			active = tc != "lost"
			return []byte("ab"), nil
		}, &ack)
		if (err == nil) != (tc == "confirmed") || h.killed != (err != nil) || tc == "lost" && (!errors.Is(err, ErrInactive) || h.written != 0) {
			t.Fatal(tc, h, err)
		}
	}
}

func TestRunEndsDuringConnect(t *testing.T) {
	var connected atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /sandboxes/box":
			_, _ = fmt.Fprint(w, `{"sandboxID":"box","state":"running"}`)
		case "POST /sandboxes/box/connect":
			connected.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"sandboxID":"box"}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	t.Setenv("AGENTBOX_API_KEY", "test")
	t.Setenv("AGENTBOX_API_URL", srv.URL)
	a, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	target := Target{ID: "box", Workspace: "/workspace", Check: func(context.Context) (bool, error) { return !connected.Load(), nil }}
	err = a.Import(t.Context(), target, sandbox.Manifest{Timeout: 10}, nil)
	if !errors.Is(err, ErrInactive) || !connected.Load() {
		t.Fatal(err)
	}
}
