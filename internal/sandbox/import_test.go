package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestImport(t *testing.T) {
	m := Manifest{BotID: 12, Batch: "active", Limit: 6, Timeout: 120, Files: []Attachment{{1, "a", "a.txt", 4, 4}, {2, "b", "b.txt", 4, 4}, {3, "c", "c.txt", 0, 4}, {4, "d", "d.txt", 0, 4}}}
	var data bytes.Buffer
	err := m.Stream(t.Context(), &data, func(_ context.Context, id string, _, limit int64) ([]byte, error) {
		switch id {
		case "a":
			return []byte("data"), nil
		case "b":
			t.Fatal("attempt to download after limit")
		case "c":
			return nil, errors.New("private")
		}
		if limit != 2 {
			t.Fatal(limit)
		}
		return []byte("ok"), nil
	}, errors.New("oversize"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	run := func(body []byte, wantError bool) string {
		t.Helper()
		root := t.TempDir()
		cmd := exec.CommandContext(t.Context(), "python3", "-I", "-c", ImportScript(), "import")
		cmd.Env = []string{"ORPHEUS_WORKSPACE_PATH=" + root, "ORPHEUS_TELEGRAM_REQUEST=" + manifest}
		cmd.Stdin = bytes.NewReader(body)
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantError || (!wantError && string(out) != "OK\n") {
			t.Fatalf("%v %s", err, out)
		}
		return root
	}
	root := run(data.Bytes(), false)
	for i, want := range []string{"1.txt", "size limit", "file unavailable", "4.txt"} {
		b, err := os.ReadFile(filepath.Join(root, m.Reference(int64(i+1))))
		if err != nil || !strings.Contains(string(b), want) || strings.Contains(string(b), "private") {
			t.Fatal(string(b), err)
		}
	}
	run(data.Bytes()[:data.Len()-1], true)
}

type cancellingWriter struct {
	cancel context.CancelFunc
	bytes.Buffer
}

func (w *cancellingWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if n >= 32<<10 {
		w.cancel()
	}
	return n, err
}

func TestImportCancellation(t *testing.T) {
	for _, size := range []int64{32 << 10, 64 << 10} {
		ctx, cancel := context.WithCancel(t.Context())
		w := &cancellingWriter{cancel: cancel}
		m := Manifest{Limit: size, Files: []Attachment{{Size: size, Limit: size}}}
		err := m.Stream(ctx, w, func(context.Context, string, int64, int64) ([]byte, error) { return make([]byte, size), nil }, errors.New("too large"))
		cancel()
		if !errors.Is(err, context.Canceled) || w.Len() != 8+(32<<10) {
			t.Fatal(err, w.Len())
		}
	}
}

func TestEmptyFrame(t *testing.T) {
	m := Manifest{Limit: 4, Files: []Attachment{{Size: 4, Limit: 4}, {Limit: 4}}}
	var data bytes.Buffer
	err := m.Stream(t.Context(), &data, func(_ context.Context, _ string, _, limit int64) ([]byte, error) { return make([]byte, limit), nil }, errors.New("too large"))
	if err != nil || data.Len() != 20 || !bytes.Equal(data.Bytes()[12:], make([]byte, 8)) {
		t.Fatal(err, data.Bytes())
	}
}

func TestImportTimeout(t *testing.T) {
	m := Manifest{Timeout: 1, Batch: "deadline", Limit: 6, Files: []Attachment{{MessageID: 1, Limit: 2}, {MessageID: 2, Limit: 2}, {MessageID: 3, Limit: 2}}}
	manifest, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-c", ImportScript(), "import")
	cmd.Env = []string{"ORPHEUS_WORKSPACE_PATH=" + root, "ORPHEUS_TELEGRAM_REQUEST=" + manifest}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write([]byte{0, 0, 0, 0, 0, 0, 0, 1, 'x', 0, 0, 0, 0, 0, 0, 0, 2}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"1.bin", "deadline reached", "deadline reached"} {
		b, err := os.ReadFile(filepath.Join(root, m.Reference(int64(i+1))))
		if err != nil || !strings.Contains(string(b), want) {
			t.Fatal(string(b), err)
		}
	}
}
