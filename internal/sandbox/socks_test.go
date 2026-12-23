package sandbox

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Serve the mock Bot API directly on an authenticated SOCKS connection.
// No traffic leaves the test host.
func socksFixture(t *testing.T, remoteDNS bool, reply func(*http.Request) string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = ln.Close(); <-done })
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			err = serveSOCKS(c, remoteDNS, reply)
			_ = c.Close()
			if err != nil {
				t.Error(err)
				return
			}
		}
	}()
	scheme := "socks5"
	if remoteDNS {
		scheme = "socks5h"
	}
	return scheme + "://tester:private@" + ln.Addr().String()
}

func serveSOCKS(c net.Conn, remoteDNS bool, reply func(*http.Request) string) error {
	if err := c.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return err
	}
	r := bufio.NewReader(c)
	read := func(n int) []byte {
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil
		}
		return buf
	}
	field := func() []byte { n, _ := r.ReadByte(); return read(int(n)) }
	if !bytes.Equal(read(1), []byte{5}) || !bytes.Contains(field(), []byte{2}) {
		return fmt.Errorf("missing SOCKS authentication")
	}
	if _, err := c.Write([]byte{5, 2}); err != nil {
		return err
	}
	if !bytes.Equal(read(1), []byte{1}) || string(field()) != "tester" || string(field()) != "private" {
		return fmt.Errorf("invalid credentials")
	}
	if _, err := c.Write([]byte{1, 0}); err != nil {
		return err
	}
	if !bytes.Equal(read(3), []byte{5, 1, 0}) {
		return fmt.Errorf("invalid SOCKS CONNECT")
	}
	kind, _ := r.ReadByte()
	switch {
	case remoteDNS && kind == 3:
		if string(field()) != "localhost" {
			return fmt.Errorf("unexpected hostname")
		}
	case !remoteDNS && kind == 1:
		if !net.IP(read(4)).IsLoopback() {
			return fmt.Errorf("unexpected IPv4 address")
		}
	case !remoteDNS && kind == 4:
		if !net.IP(read(16)).IsLoopback() {
			return fmt.Errorf("unexpected IPv6 address")
		}
	default:
		return fmt.Errorf("unexpected SOCKS address type %d", kind)
	}
	if !bytes.Equal(read(2), []byte{0, 80}) {
		return fmt.Errorf("unexpected port")
	}
	if _, err := c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80}); err != nil {
		return err
	}
	req, err := http.ReadRequest(r)
	if err != nil {
		return err
	}
	defer func() { _ = req.Body.Close() }()
	_, err = io.WriteString(c, "HTTP/1.1 "+reply(req))
	return err
}

func socksHook(t *testing.T, proxy string, m Manifest, failure string) string {
	t.Helper()
	root := t.TempDir()
	data, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-s")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "NO_PROXY=*", "ORPHEUS_WORKSPACE_PATH=" + root,
		"TELEGRAM_BOT_API_URL=http://localhost", "TELEGRAM_BOT_TOKEN=12:private",
		"TELEGRAM_PROXY_URL=" + proxy, "ORPHEUS_TELEGRAM_REQUEST=" + data}
	cmd.Stdin = strings.NewReader(BeforeRun())
	out, err := cmd.CombinedOutput()
	if (err != nil) != (failure != "") || strings.TrimSpace(string(out)) != failure {
		t.Fatalf("unexpected hook result: err=%v, output=%q", err, out)
	}
	return root
}

func TestSOCKSHook(t *testing.T) {
	for _, remote := range []bool{false, true} {
		proxy := socksFixture(t, remote, func(r *http.Request) string {
			const ok = "200 OK\r\nConnection: close\r\n\r\n"
			switch r.Method + " " + r.URL.Path {
			case "POST /bot12:private/getMe":
				return "100 Continue\r\n\r\nHTTP/1.1 " + ok + `{"ok":true,"result":{"id":12}}`
			case "POST /bot12:private/getFile":
				return ok + fmt.Sprintf(`{"ok":true,"result":{"file_path":"docs/%s"}}`, r.FormValue("file_id"))
			case "GET /file/bot12:private/docs/good":
				return ok + "data"
			case "GET /file/bot12:private/docs/big":
				return ok + "oversize"
			case "GET /file/bot12:private/docs/moved":
				return "302 Found\r\nLocation: /file/bot12:private/docs/good\r\n\r\nredirect body larger than the budget"
			default:
				t.Error("unexpected API request")
				return "404 Not Found\r\n\r\n"
			}
		})
		m := Manifest{BotID: 12, Batch: "test", Timeout: 15, Limit: 4}
		socksHook(t, proxy, m, "")
		m.Files = []Attachment{{1, "big", "big.txt", 0, 4}, {2, "moved", "bad.txt", 0, 4}, {3, "good", "good.txt", 4, 4}}
		root := socksHook(t, proxy, m, "")
		dir := filepath.Join(root, ".orpheus/telegram/test")
		for name, want := range map[string]string{"1.json": "size limit", "2.json": "unavailable", "3.txt": "data"} {
			body, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !strings.Contains(string(body), want) {
				t.Fatal(name, err, string(body))
			}
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 4 {
			t.Fatal(entries, err)
		}
	}
}

func TestSOCKSDiagnostics(t *testing.T) {
	m := Manifest{BotID: 12, Timeout: 10}
	socksHook(t, "socks5://127.0.0.1:0", m, "")
	m.Files = []Attachment{{1, "doc", "doc.txt", 4, 4}}
	proxy := socksFixture(t, true, func(*http.Request) string { return "401 Unauthorized\r\n\r\nprivate" })
	const prefix = "Telegram input preparation failed at "
	socksHook(t, proxy, m, prefix+"getMe (HTTP 401)")
	oversized := socksFixture(t, true, func(*http.Request) string {
		return "503 Unavailable\r\n\r\n" + strings.Repeat("x", 65537)
	})
	socksHook(t, oversized, m, prefix+"getMe (HTTP 503)")
	socksHook(t, proxy+"\nurl=private", m, prefix+"getMe (invalid connection settings)")
	socksHook(t, "socks5://tester:private@127.0.0.1:0", m, prefix+"getMe (curl exit 7)")
}
