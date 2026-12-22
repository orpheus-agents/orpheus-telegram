package telegram

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

func TestResolveBots(t *testing.T) {
	t.Setenv("FIRST", "one")
	t.Setenv("ALIAS", "one")
	t.Setenv("SECOND", "two")
	p := config.Process{ProxyURL: "http://proxy"}
	for i, name := range []string{"FIRST", "ALIAS", "SECOND"} {
		w := config.Workflow{ID: name, AllowedChatIDs: []int64{-int64(i + 1)}}
		w.Telegram.TokenEnv = name
		p.Workflows = append(p.Workflows, w)
	}
	calls := 0
	var hooks atomic.Int32
	counts := map[string]*atomic.Int32{"one": {}, "two": {}}
	factory := func(token, proxy string) (*Client, error) {
		calls++
		if proxy != p.ProxyURL || token == "" {
			t.Error("wrong credentials or proxy")
		}
		return testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/getWebhookInfo") {
				hooks.Add(1)
				_, _ = fmt.Fprint(w, `{"ok":true,"result":{"url":""}}`)
				return
			}
			if !strings.HasSuffix(r.URL.Path, "/getMe") {
				t.Error("wrong method")
			}
			counts[token].Add(1)
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":12,"is_bot":true,"username":"OpsBot"}}`)
		}), nil
	}
	bots, err := resolveBots(t.Context(), p, factory)
	if err != nil || len(bots) != 1 || len(bots[12].Workflows) != 3 || calls != 2 || hooks.Load() != 1 {
		t.Fatal(calls, err)
	}
	for _, count := range counts {
		if count.Load() != 1 {
			t.Fatalf("expected one getMe call per token, got %d", count.Load())
		}
	}
	p.Workflows[1].Telegram.BotID = new(int64(14))
	if _, err := resolveBots(t.Context(), p, factory); err == nil || !strings.Contains(err.Error(), "ALIAS") {
		t.Fatal(err)
	}
	p.Workflows[1].Telegram.BotID = new(int64(12))
	p.Workflows[2].AllowedChatIDs = []int64{-1}
	if _, err := resolveBots(t.Context(), p, factory); err == nil {
		t.Fatal("ambiguous route")
	}
}

func TestMissingToken(t *testing.T) {
	w := config.Workflow{ID: "ops"}
	w.Telegram.TokenEnv = "TEST_MISSING_TOKEN"
	t.Setenv(w.Telegram.TokenEnv, "")
	if _, err := Connect(t.Context(), config.Process{Workflows: []config.Workflow{w}}); err == nil {
		t.Fatal("missing token")
	}
}

func TestWebhookRejected(t *testing.T) {
	for _, reply := range []string{`{"ok":true,"result":{"url":"https://example.com/secret"}}`, `{"ok":false,"error_code":401,"description":"secret"}`, `{"ok":true,"result":null}`, `{"ok":true,"result":{}}`, `{"ok":true,"result":{"url":null}}`, `{"ok":true,"result":{"url":42}}`} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/getMe") {
				_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":12,"is_bot":true,"username":"OpsBot"}}`)
				return
			}
			_, _ = fmt.Fprint(w, reply)
		})
		_, err := resolveBots(t.Context(), config.Process{Workflows: []config.Workflow{{ID: "ops"}}}, func(string, string) (*Client, error) { return c, nil })
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal(err)
		}
	}
}
