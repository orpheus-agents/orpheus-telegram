package telegram

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := newClient("123:"+strings.Repeat("x", 35), "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestPollUsesOnlyCommittedOffset(t *testing.T) {
	offsets := make(chan int, 4)
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Offset  int      `json:"offset"`
			Timeout int      `json:"timeout"`
			Allowed []string `json:"allowed_updates"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
		}
		if !strings.HasSuffix(r.URL.Path, "/getUpdates") || in.Timeout != 30 || !slices.Equal(in.Allowed, []string{"message", "edited_message", "my_chat_member"}) {
			t.Error(in)
		}
		offsets <- in.Offset
		if in.Offset == 13 {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":[]}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":[{"update_id":11},{"update_id":12}]}`)
	})
	ctx := t.Context()
	old := Cursor{Offset: 11, LastUpdate: time.Now()}
	var next Cursor
	for range 2 {
		page, candidate, err := client.Poll(ctx, old)
		if err != nil || len(page) != 2 || candidate.Offset != 13 || candidate.LastUpdate.IsZero() {
			t.Fatal(page, candidate, err)
		}
		next = candidate
	}
	if _, cursor, err := client.Poll(ctx, next); err != nil || cursor != next {
		t.Fatal(cursor, err)
	}
	if _, cursor, err := client.Poll(ctx, Cursor{Offset: 999, LastUpdate: time.Now().Add(-8 * 24 * time.Hour)}); err != nil || cursor.Offset != 13 {
		t.Fatal(cursor, err)
	}
	for _, expected := range []int{11, 11, 13, 0} {
		if got := <-offsets; got != expected {
			t.Fatalf("offset %d, want %d", got, expected)
		}
	}
}

func TestSendToTopic(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":123,"is_bot":true,"username":"OpsBot"}}`)
			return
		}
		var in struct {
			ChatID int64  `json:"chat_id"`
			Thread int64  `json:"message_thread_id"`
			Action string `json:"action"`
			Text   string `json:"text"`
			Rich   struct {
				Markdown string `json:"markdown"`
			} `json:"rich_message"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
		}
		if in.ChatID != -1001234567890 || in.Thread != 42 {
			t.Error(in)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendChatAction") && in.Action == "typing":
			_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
			return
		case strings.HasSuffix(r.URL.Path, "/sendRichMessage") && in.Rich.Markdown == "**ok**":
		case strings.HasSuffix(r.URL.Path, "/sendMessage") && in.Text == "**ok**":
		default:
			t.Errorf("unexpected request: %+v", in)
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":77}}`)
	})
	ctx := t.Context()
	me, err := client.Me(ctx)
	if err != nil || me.ID != 123 || me.Username != "OpsBot" {
		t.Fatal(me, err)
	}
	topic := config.Topic{ChatID: -1001234567890, TopicID: 42}
	if err := client.Typing(ctx, topic); err != nil {
		t.Fatal(err)
	}
	for _, rich := range []bool{false, true} {
		if id, err := client.Send(ctx, topic, "**ok**", rich); err != nil || id != 77 {
			t.Fatal(id, err)
		}
	}
}

func TestTelegramErrors(t *testing.T) {
	for _, tc := range []struct {
		code        int
		description string
		delay       time.Duration
		markup      bool
	}{
		{429, "limited", 3 * time.Second, false},
		{400, "Bad Request: can't parse entities", 0, true},
		{400, "Bad Request: chat not found", 0, false},
		{400, "Bad Request: can't parse reply parameters", 0, false},
	} {
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
			_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"%s %s","parameters":{"retry_after":%d}}`, tc.code, tc.description, r.URL.Path, int(tc.delay.Seconds()))
		})
		_, err := client.Send(t.Context(), config.Topic{ChatID: 1}, "text", true)
		api, ok := errors.AsType[*APIError](err)
		if !ok || api.Code != tc.code || api.InvalidMarkup != tc.markup || api.RetryAfter != tc.delay || strings.Contains(err.Error(), "123:") {
			t.Fatalf("error: %v", err)
		}
	}
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			t.Error("followed a Telegram redirect")
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"id":123,"is_bot":true,"username":"OpsBot"}}`)
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	})
	if _, err := c.Me(t.Context()); err == nil || strings.Contains(err.Error(), "123:") {
		t.Fatal("unexpected redirect result", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := c.Poll(ctx, Cursor{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := NewClient("invalid", ""); err == nil {
		t.Fatal("invalid token")
	}
	if _, err := NewClient("invalid", "ftp://secret@proxy"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("invalid proxy")
	}
}

func TestGeneralUsesChatSend(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
		}
		if _, ok := in["message_thread_id"]; ok {
			t.Error("unexpected General thread ID")
		}
		if strings.HasSuffix(r.URL.Path, "/sendChatAction") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":77}}`)
	})
	topic := config.Topic{ChatID: -1, TopicID: 1}
	if err := client.Typing(t.Context(), topic); err != nil {
		t.Fatal(err)
	}
	for _, rich := range []bool{false, true} {
		if _, err := client.Send(t.Context(), topic, "ok", rich); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPollAfterDelayedReceipt(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Offset int64 `json:"offset"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil || in.Offset != 0 {
			t.Error(in, err)
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":[{"update_id":3000000}]}`)
	})
	created := time.Now().Add(-7*24*time.Hour - time.Minute)
	page, next, err := client.Poll(t.Context(), Cursor{Offset: 3000005, LastUpdate: created.Add(12 * time.Hour)})
	if err != nil || len(page) != 1 || next.Offset != 3000001 {
		t.Fatal(page, next, err)
	}
}
