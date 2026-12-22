package telegram

import (
	"fmt"
	"net/http"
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
	factory := func(token, proxy string) (*Client, error) {
		calls++
		if proxy != p.ProxyURL || token == "" {
			t.Error("wrong credentials or proxy")
		}
		return testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":12,"is_bot":true,"username":"OpsBot"}}`)
		}), nil
	}
	bots, err := resolveBots(t.Context(), p, factory)
	if err != nil || len(bots) != 1 || len(bots[12].Workflows) != 3 || calls != 2 {
		t.Fatal(calls, err)
	}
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
