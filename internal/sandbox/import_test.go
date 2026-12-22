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
		if (err != nil) != wantError {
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
