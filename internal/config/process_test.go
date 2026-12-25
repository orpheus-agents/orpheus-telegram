package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadProcess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ops.md"), []byte(base+"---\n\nCheck incidents.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"DATABASE_URL": "postgres://db/telegram", "ORPHEUS_BASE_URL": "http://orpheus:8000", "ORPHEUS_API_KEY": "private", "TELEGRAM_PROXY_URL": "http://proxy", "MAX_REQUEST_BYTES": "", "ORPHEUS_CATALOG_TIMEOUT": "", "WORKFLOWS_DIR": dir, "OPS_TOKEN": "token",
	} {
		t.Setenv(name, value)
	}
	p, err := LoadProcess()
	if err != nil || p.OrpheusURL != "http://orpheus:8000" || p.ProxyURL != "http://proxy" || p.CatalogTimeout != 30*time.Second || p.MaxRequestBytes != 1<<20 || len(p.Workflows) != 1 {
		t.Fatal("unexpected configuration", err)
	}
	t.Run("catalog deadline", func(t *testing.T) {
		t.Setenv("ORPHEUS_CATALOG_TIMEOUT", "2m")
		p, err := LoadProcess()
		if err != nil || p.CatalogTimeout != 2*time.Minute {
			t.Fatal(p.CatalogTimeout, err)
		}
		for _, v := range []string{"private", "0s", "-1m", "500ms"} {
			t.Setenv("ORPHEUS_CATALOG_TIMEOUT", v)
			if _, err := LoadProcess(); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatal(err)
			}
		}
	})
	t.Run("explicit limit", func(t *testing.T) {
		t.Setenv("MAX_REQUEST_BYTES", "16384")
		p, err := LoadProcess()
		if err != nil || p.MaxRequestBytes != 16384 {
			t.Fatal(p.MaxRequestBytes, err)
		}
		t.Setenv("MAX_REQUEST_BYTES", "16383")
		if _, err := LoadProcess(); err == nil {
			t.Fatal("accepted limit below minimum")
		}
	})
	for _, name := range []string{"DATABASE_URL", "ORPHEUS_BASE_URL", "ORPHEUS_API_KEY", "OPS_TOKEN", "MAX_REQUEST_BYTES"} {
		t.Run(name, func(t *testing.T) {
			value := ""
			if name == "MAX_REQUEST_BYTES" {
				value = "1048577"
			}
			t.Setenv(name, value)
			if _, err := LoadProcess(); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatal("missing or unsafe configuration error")
			}
		})
	}
}

func TestListenAddress(t *testing.T) {
	for in, want := range map[string]string{"": ":8080", "[::]:8081": "[::]:8081", ":0": "", ":65536": "", "invalid": "", "127.0.0.1:1234": "127.0.0.1:1234"} {
		t.Setenv("LISTEN_ADDR", in)
		if got, err := ListenAddress(); got != want || (err != nil) != (want == "") {
			t.Fatal(in, got, err)
		}
	}
}

func TestVoiceProcess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ops.md"), []byte(base+"voice: {mode: all}\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"WORKFLOWS_DIR": dir, "OPS_TOKEN": "test", "DATABASE_URL": "db", "ORPHEUS_BASE_URL": "url", "ORPHEUS_API_KEY": "key", "TELEGRAM_PROXY_URL": "https://other", "TRANSCRIPTION_API_KEY": "", "TRANSCRIPTION_BASE_URL": "", "TRANSCRIPTION_PROXY_URL": "", "TRANSCRIPTION_MODEL": ""} {
		t.Setenv(name, value)
	}
	if _, err := LoadProcess(); err == nil || !strings.Contains(err.Error(), "TRANSCRIPTION_API_KEY") {
		t.Fatal(err)
	}
	t.Setenv("TRANSCRIPTION_API_KEY", "test")
	if p, err := LoadProcess(); err != nil || p.Transcription != (Transcription{"test", "gpt-transcribe", "https://api.openai.com/v1", ""}) {
		t.Fatal("wrong defaults", err)
	}
}
