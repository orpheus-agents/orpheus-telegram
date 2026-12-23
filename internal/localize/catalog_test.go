package localize

import (
	"encoding/json/v2"
	"os"
	"strings"
	"testing"
)

func TestCompleteCatalogs(t *testing.T) {
	expected := []Key{ID, Help, Transcript, Voice, VoiceFailed, VoiceLimit, NewDialog, Stopping, NoRun, NoSession, Status, Conflict, ProfileRemoved, RequestRejected, TooLarge, RunTimeout, RunStopped, RunCancelled, RunFailed, SessionLost, BudgetExceeded, Undelivered}
	for _, lang := range []string{"en", "ru"} {
		t.Setenv("TELEGRAM_LANGUAGE", lang)
		cat, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := catalogs.ReadFile(lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var templates map[Key]string
		if err := json.Unmarshal(raw, &templates); err != nil {
			t.Fatal(err)
		}
		for _, key := range expected {
			if strings.TrimSpace(templates[key]) == "" {
				t.Errorf("%s missing %s", lang, key)
			}
			delete(templates, key)
			for _, d := range []Data{{}, {UserID: 10, ChatID: -1001234567890, TopicID: 42, Profile: "default", Active: true, Tokens: 22, Limit: 100}} {
				text, err := cat.Text(key, d)
				if err != nil || text == "" || strings.Contains(text, "<no value>") {
					t.Errorf("%s %s: %q, %v", lang, key, text, err)
				}
			}
		}
		for extra := range templates {
			t.Errorf("untested key %s in %s", extra, lang)
		}
	}
}

func TestLanguage(t *testing.T) {
	t.Setenv("TELEGRAM_LANGUAGE", "ru")
	cat, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("TELEGRAM_LANGUAGE"); err != nil {
		t.Fatal(err)
	}
	en, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		c    *Catalog
		data Data
		want string
	}{
		{en, Data{UserID: 11, ChatID: 11}, "User ID: 11\nChat ID: 11"},
		{cat, Data{ChatID: -1234}, "ID чата: -1234"},
		{cat, Data{UserID: 11, ChatID: -1234, TopicID: 42}, "ID пользователя: 11\nID чата: -1234\nID темы: 42"},
	} {
		got, err := tc.c.Text(ID, tc.data)
		if err != nil || got != tc.want {
			t.Errorf("got %q, %v; want %q", got, err, tc.want)
		}
	}
	if _, err := cat.Text("missing", Data{}); err == nil {
		t.Fatal("missing translation accepted")
	}
	for _, bad := range []string{"", "de", "ru-RU"} {
		t.Setenv("TELEGRAM_LANGUAGE", bad)
		if _, err := Load(); err == nil {
			t.Errorf("accepted language %q", bad)
		}
	}
}
