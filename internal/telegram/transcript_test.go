package telegram

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
)

func TestTranscript(t *testing.T) {
	for lang, title := range map[string]string{"en": "Transcript", "ru": "Расшифровка"} {
		t.Setenv("TELEGRAM_LANGUAGE", lang)
		c, err := localize.Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"<hi> **bold** 🚀", strings.Repeat("🎙", 4096), strings.Repeat("Длинное слово ", 450)} {
			var joined strings.Builder
			calls := 0
			Transcript(c, 42, text, func(part string, offset int) bool {
				calls++
				h, b, _ := strings.Cut(part, "\n")
				if !strings.HasPrefix(h, "🎙 "+title+" · 0:42") || offset != len(utf16.Encode([]rune(h)))+1 || units(part) > 4096 || b == "" {
					t.Fatal(h, offset)
				}
				joined.WriteString(b)
				return true
			})
			if joined.String() != text || units(text) > 4096 && calls < 2 {
				t.Fatal(calls)
			}
		}
	}
}

func TestTranscriptSend(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var in telego.SendMessageParams
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
			return
		}
		if !in.DisableNotification || in.MessageThreadID != 4 || in.ReplyParameters == nil || in.ReplyParameters.MessageID != 99 || in.ReplyParameters.AllowSendingWithoutReply || in.LinkPreviewOptions == nil || !in.LinkPreviewOptions.IsDisabled || in.ParseMode != "" || len(in.Entities) != 1 || in.Entities[0].Type != "expandable_blockquote" || in.Entities[0].Offset != 3 || in.Entities[0].Length != 4 {
			t.Error("wrong transcript options")
		}
		w.WriteHeader(400)
		_, _ = fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"message to be replied not found"}`)
	})
	if _, err := c.Send(t.Context(), config.Topic{ChatID: 7, TopicID: 4}, "🎙\n🚀**", SendOptions{Silent: true, ReplyTo: new(int64(99)), QuoteOffset: 3}); err == nil {
		t.Fatal("missing original")
	}
	catalog, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	Transcript(catalog, 42, strings.Repeat("a", 9000), func(string, int) bool { calls++; return false })
	if calls != 1 {
		t.Fatal(calls)
	}
}
