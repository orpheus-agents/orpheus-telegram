package sandbox

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runHook(t *testing.T, server, root string, m Manifest, wantError bool) {
	t.Helper()
	data, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-s")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "ORPHEUS_WORKSPACE_PATH=" + root, "TELEGRAM_BOT_API_URL=" + server, "TELEGRAM_BOT_TOKEN=12:private", "ORPHEUS_TELEGRAM_REQUEST=" + data}
	cmd.Stdin = strings.NewReader(BeforeRun())
	out, err := cmd.CombinedOutput()
	if (err != nil) != wantError || strings.Contains(string(out), "private") || strings.Contains(string(out), server) {
		t.Fatalf("hook: %v %s", err, out)
	}
}

func TestTextHookNeedsNoTelegramClient(t *testing.T) {
	data, err := (Manifest{Timeout: 10, BotID: 12}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-s")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "ORPHEUS_TELEGRAM_REQUEST=" + data}
	cmd.Stdin = strings.NewReader(BeforeRun())
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatal(err, string(out))
	}
}

func TestHook(t *testing.T) {
	var checks, downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot12:private/getMe":
			checks.Add(1)
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":12}}`)
		case "/bot12:private/getFile":
			downloads.Add(1)
			id := r.FormValue("file_id")
			if id == "large" {
				t.Error("requested known oversized file")
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"file_path":"docs/%s"}}`, id)
		case "/file/bot12:private/docs/good":
			_, _ = fmt.Fprint(w, "data")
		case "/file/bot12:private/docs/unknown":
			w.(http.Flusher).Flush()
			_, _ = fmt.Fprint(w, "exceeds")
		case "/file/bot12:private/docs/redirect":
			http.Redirect(w, r, "/other", http.StatusFound)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	root := t.TempDir()
	m := Manifest{Timeout: 120, BotID: 12, Batch: "batch", Limit: 6}
	runHook(t, server.URL, root, m, false)
	if checks.Load() != 0 || downloads.Load() != 0 {
		t.Fatal("text input contacted Telegram")
	}
	m.Files = []Attachment{
		{1, "large", "large", 10, 8},
		{2, "unknown", "big.mp4", 0, 6},
		{3, "redirect", "bad", 0, 8},
		{4, "good", "../../notes.json", 4, 4},
		{5, "good", "photo.jpg", 4, 4},
	}
	m.BotID = 13
	runHook(t, server.URL, root, m, true)
	if checks.Load() != 1 || downloads.Load() != 0 {
		t.Fatal("expected only a bot identity check on mismatch")
	}
	m.BotID = 12
	runHook(t, server.URL, root, m, false)
	if checks.Load() != 2 || downloads.Load() == 0 {
		t.Fatal("expected one check before the file batch")
	}
	for i, want := range []string{"size limit", "size limit", "unavailable", "4.bin", "size limit"} {
		data, err := os.ReadFile(filepath.Join(root, m.Reference(int64(i+1))))
		if err != nil || !strings.Contains(string(data), want) || strings.Contains(string(data), "private") {
			t.Fatal(string(data), err)
		}
	}
	dir := filepath.Join(root, ".orpheus", "telegram", "batch")
	data, err := os.ReadFile(filepath.Join(dir, "4.bin"))
	if err != nil || string(data) != "data" {
		t.Fatal(string(data), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 6 {
		t.Fatal(entries, err)
	}
	other := t.TempDir()
	if err := os.Symlink(root, filepath.Join(other, ".orpheus")); err != nil {
		t.Fatal(err)
	}
	runHook(t, server.URL, other, m, true)
	m.Batch = "../outside"
	runHook(t, server.URL, root, m, true)
}

func TestRetryAndDeadline(t *testing.T) {
	var retry atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":12}}`)
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			id := r.FormValue("file_id")
			if id == "first" && retry.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"file_path":"docs/%s"}}`, id)
		default:
			if strings.HasSuffix(r.URL.Path, "/slow") {
				time.Sleep(1200 * time.Millisecond)
			}
			_, _ = fmt.Fprint(w, "data")
		}
	}))
	defer srv.Close()
	root := t.TempDir()
	m := Manifest{BotID: 12, Batch: "same", Limit: 4, Timeout: 120, Files: []Attachment{{1, "first", "a.txt", 4, 4}, {2, "second", "b.txt", 4, 4}}}
	runHook(t, srv.URL, root, m, false)
	retry.Store(true)
	runHook(t, srv.URL, root, m, false)
	dir := filepath.Join(root, ".orpheus", "telegram", "same")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 || entries[2].Name() != "2.txt" {
		t.Fatal(entries, err)
	}
	m.Timeout = 1
	m.Batch = "slow"
	m.Files[0].FileID = "slow"
	runHook(t, srv.URL, root, m, false)
	for _, f := range m.Files {
		b, err := os.ReadFile(filepath.Join(root, m.Reference(f.MessageID)))
		if err != nil || !strings.Contains(string(b), "deadline") {
			t.Fatal(string(b), err)
		}
	}
}
