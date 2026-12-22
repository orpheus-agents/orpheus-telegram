package main

import (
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
