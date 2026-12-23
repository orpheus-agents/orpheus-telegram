package sandbox

import (
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHTTPSProxyHook(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /bot12:private/getMe":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":12}}`)
		case "POST /bot12:private/getFile":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"file_path":"doc.txt"}}`)
		case "GET /file/bot12:private/doc.txt":
			_, _ = io.WriteString(w, "data")
		default:
			t.Error("unexpected Bot API request")
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	var tunnels atomic.Int32
	proxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Method != "CONNECT" || r.Host != api.Listener.Addr().String() {
			t.Error("expected CONNECT over TLS to the test API")
			w.WriteHeader(400)
			return
		}
		tunnels.Add(1)
		upstream, err := net.Dial("tcp", api.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = upstream.Close() }()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = client.Close() }()
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
	}))
	defer proxy.Close()

	// Both httptest servers use Go's test certificate. Trust it separately
	// at each TLS layer without changing the system certificate store.
	cert := filepath.Join(t.TempDir(), "test.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	m := Manifest{BotID: 12, Batch: "test", Timeout: 10, Limit: 4, Files: []Attachment{{1, "doc", "doc.txt", 4, 4}}}
	data, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                 string
		trustProxy, trustAPI bool
	}{
		{"untrusted proxy", false, true},
		{"untrusted API", true, false},
		{"trusted proxy and API", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tunnels.Load()
			root := t.TempDir()
			args := `"curl", "-q"`
			if tc.trustProxy {
				args += fmt.Sprintf(`, "--proxy-cacert", %q`, cert)
			}
			if tc.trustAPI {
				args += fmt.Sprintf(`, "--cacert", %q`, cert)
			}
			cmd := exec.CommandContext(t.Context(), "sh", "-s")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "NO_PROXY=*", "ORPHEUS_WORKSPACE_PATH=" + root,
				"TELEGRAM_BOT_API_URL=" + api.URL, "TELEGRAM_BOT_TOKEN=12:private",
				"TELEGRAM_PROXY_URL=" + proxy.URL, "ORPHEUS_TELEGRAM_REQUEST=" + data}
			cmd.Stdin = strings.NewReader(strings.Replace(BeforeRun(), `"curl", "-q"`, args, 1))
			out, err := cmd.CombinedOutput()
			if !tc.trustAPI || !tc.trustProxy {
				if (tunnels.Load() > before) != tc.trustProxy {
					t.Fatal("unexpected CONNECT after proxy certificate verification")
				}
				// curl can report a rejected inner certificate as a TLS handshake failure.
				msg := strings.TrimSpace(string(out))
				if err == nil || (msg != "Telegram input preparation failed at getMe (curl exit 60)" &&
					msg != "Telegram input preparation failed at getMe (curl exit 35)") {
					t.Fatal("unexpected certificate error", err, string(out))
				}
				return
			}
			if tunnels.Load()-before != 3 || err != nil || len(out) != 0 {
				t.Fatal(err, string(out))
			}
			file, err := os.ReadFile(filepath.Join(root, ".orpheus/telegram/test/1.txt"))
			if err != nil || string(file) != "data" {
				t.Fatal(err, string(file))
			}
		})
	}
}
