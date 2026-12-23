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

	ta "github.com/mymmrac/telego/telegoapi"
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
			Silent bool   `json:"disable_notification"`
			Rich   struct {
				Markdown string `json:"markdown"`
			} `json:"rich_message"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
		}
		if in.ChatID != -1001234567890 || in.Thread != 42 || (!in.Silent && in.Action == "") {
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
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":77,"chat":{"id":-1001234567890},"is_topic_message":true,"message_thread_id":42}}`)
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
		if id, err := client.Send(ctx, topic, "**ok**", SendOptions{Rich: rich, Silent: true}); err != nil || id != 77 {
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
		_, err := client.Send(t.Context(), config.Topic{ChatID: 1}, "text", SendOptions{Rich: true})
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
	for _, invalid := range []string{"", "123:short-secret"} {
		if _, err := NewClient(invalid, ""); err == nil || err.Error() != "invalid Telegram bot token format" {
			t.Fatal("expected a safe token format diagnostic")
		}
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
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":77,"chat":{"id":-1,"type":"supergroup","is_forum":true}}}`)
	})
	topic := config.Topic{ChatID: -1, TopicID: 1}
	if err := client.Typing(t.Context(), topic); err != nil {
		t.Fatal(err)
	}
	for _, rich := range []bool{false, true} {
		if _, err := client.Send(t.Context(), topic, "ok", SendOptions{Rich: rich}); err != nil {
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

func TestReceiptDestination(t *testing.T) {
	for _, tc := range []struct {
		chat, thread int64
		topic, match bool
	}{
		{8, 12, true, false}, {8, 0, false, false}, {7, 11, true, false}, {7, 12, true, true}, {7, 0, true, false}, {-5, 33, false, true},
	} {
		c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":77,"chat":{"id":%d},"is_topic_message":%t,"message_thread_id":%d}}`, tc.chat, tc.topic, tc.thread)
		})
		dest := config.Topic{ChatID: 7, TopicID: 12}
		if tc.chat < 0 {
			dest = config.Topic{ChatID: -5}
		}
		for _, rich := range []bool{false, true} {
			id, err := c.Send(t.Context(), dest, "ok", SendOptions{Rich: rich})
			if tc.match && (err != nil || id != 77) || !tc.match && (id != 0 || !errors.Is(err, ErrWrongDestination)) {
				t.Fatal(tc, id, err)
			}
		}
	}
}

func TestGroupReplyAndReaction(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Chat   int64 `json:"chat_id"`
			Thread int   `json:"message_thread_id"`
			Reply  *struct {
				ID       int  `json:"message_id"`
				Fallback bool `json:"allow_sending_without_reply"`
			} `json:"reply_parameters"`
			ID        int `json:"message_id"`
			Reactions []struct {
				Type  string `json:"type"`
				Emoji string `json:"emoji"`
			} `json:"reaction"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
		}
		if strings.HasSuffix(r.URL.Path, "/setMessageReaction") {
			if in.Chat != -8 || in.ID != 44 || len(in.Reactions) != 1 || in.Reactions[0].Emoji != "👀" || in.Reactions[0].Type != "emoji" {
				t.Error(in)
			}
			_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
			return
		}
		if in.Chat < 0 && (in.Thread != 42 || in.Reply == nil || in.Reply.ID != 44 || !in.Reply.Fallback) || in.Chat > 0 && in.Reply != nil {
			t.Error(in)
		}
		_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":77,"chat":{"id":%d},"is_topic_message":true,"message_thread_id":42}}`, in.Chat)
	})
	for _, chat := range []int64{-8, 8} {
		for _, rich := range []bool{false, true} {
			if _, err := client.Send(t.Context(), config.Topic{ChatID: chat, TopicID: 42}, "done", SendOptions{Rich: rich, ReplyTo: new(int64(44))}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := client.React(t.Context(), -8, 44); err != nil {
		t.Fatal(err)
	}
}

func TestAPIErrorDuringShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := safeError(ctx, &ta.Error{ErrorCode: 429})
	if e, ok := errors.AsType[*APIError](err); !ok || e.Code != 429 {
		t.Fatal(err)
	}
	if err := safeError(ctx, errors.New("transport")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
