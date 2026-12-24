package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
)

func TestCommand(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	for _, args := range [][]string{{"migrate", "up"}, {"migrate", "down"}, {"migrate"}, {"migrate", "reset"}, {"validate", "extra"}, {"start"}, nil} {
		if err := run(t.Context(), args); err == nil {
			t.Fatal(args)
		}
	}
	t.Setenv("TELEGRAM_LANGUAGE", "unsupported")
	if err := run(t.Context(), []string{"validate"}); err == nil || !strings.Contains(err.Error(), "TELEGRAM_LANGUAGE") {
		t.Fatal(err)
	}
}

func TestValidateWorkflows(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("WORKFLOWS_DIR", "../../workflows")
	if err := run(t.Context(), []string{"validate-workflows"}); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"validate-workflows", "extra"}); err == nil {
		t.Fatal("accepted extra argument")
	}
	dir := t.TempDir()
	t.Setenv("WORKFLOWS_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "bad.md"), []byte("missing front matter"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"validate-workflows"}); err == nil || !strings.Contains(err.Error(), "bad.md") {
		t.Fatal("expected a workflow file error", err)
	}
}

func TestMigrate(t *testing.T) {
	t.Setenv("DATABASE_URL", testdb.Schema(t))
	for _, action := range []string{"up", "down"} {
		if err := run(t.Context(), []string{"migrate", action}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExampleWorkflow(t *testing.T) {
	flows, err := config.LoadWorkflows("../../workflows")
	if err != nil || len(flows) != 1 {
		t.Fatal(err)
	}
	w := flows[0]
	if !w.DirectMessages || len(w.AllowedUserIDs)+len(w.AllowedChatIDs)+len(w.AllowedTopics) != 0 || w.Files.Service != "telegram" {
		t.Fatal("example must require explicit access and use the Telegram service")
	}
}

func TestValidateRejectsMalformedDSN(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:private-value@localhost:invalid/telegram")
	t.Setenv("WORKFLOWS_DIR", "../../workflows")
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	t.Setenv("TELEGRAM_BOT_TOKEN", "test")
	t.Setenv("ORPHEUS_BASE_URL", "http://localhost:8000")
	t.Setenv("ORPHEUS_API_KEY", "test")
	t.Setenv("MAX_REQUEST_BYTES", "")
	if err := run(t.Context(), []string{"validate"}); err == nil || err.Error() != "invalid database configuration" {
		t.Fatal("expected sanitized database error")
	}
}

func TestHealthcheck(t *testing.T) {
	for _, code := range []int{200, 503, 302} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/readyz" {
				t.Error(r.URL.Path)
			}
			w.WriteHeader(code)
		}))
		t.Setenv("LISTEN_ADDR", srv.Listener.Addr().String())
		t.Setenv("DATABASE_URL", "")
		err := run(t.Context(), []string{"healthcheck"})
		srv.Close()
		if (err == nil) != (code == 200) {
			t.Fatal(code, err)
		}
	}
}

func TestLocalHealthcheck(t *testing.T) {
	if hosts, err := probeHosts("192.0.2.15"); err == nil || len(hosts) != 0 {
		t.Fatal("nonlocal probe", hosts)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if x, ok := a.(*net.IPNet); ok && !x.IP.IsLoopback() {
			if _, err := probeHosts(x.IP.String()); err != nil {
				t.Fatal(err)
			}
		}
	}
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp6", "[::1]:0")
	if err != nil {
		t.Skip("IPv6 loopback unavailable")
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	for _, host := range []string{"", "::"} {
		t.Setenv("LISTEN_ADDR", net.JoinHostPort(host, port))
		if err := healthcheck(t.Context()); err != nil {
			t.Fatal(host, err)
		}
	}
}
