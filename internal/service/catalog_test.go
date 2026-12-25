package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

func TestCatalogWaitAndValidate(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "private details", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	p := config.Process{OrpheusURL: server.URL, OrpheusKey: "key", CatalogTimeout: 30 * time.Second, Workflows: []config.Workflow{{ID: "one", Profile: "default", SandboxTemplate: "linux"}}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := connectOrpheus(ctx, p, false); err == nil || !strings.Contains(err.Error(), "HTTP 503") || strings.Contains(err.Error(), "private") || calls.Load() != 1 {
		t.Fatal("validate must make a single pass", err)
	}
	wait, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := connectOrpheus(wait, p, true); done <- err }()
	for calls.Load() < 2 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) || calls.Load() != 2 {
		t.Fatal("shutdown while waiting for Orpheus", err)
	}
}
