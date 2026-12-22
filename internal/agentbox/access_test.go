package agentbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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
