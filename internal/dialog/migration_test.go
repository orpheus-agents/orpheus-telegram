package dialog

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

func TestMigration(t *testing.T) {
	for _, m := range []*telego.Message{
		{Chat: telego.Chat{ID: -1, Type: "group"}, MigrateToChatID: -100},
		{Chat: telego.Chat{ID: -100, Type: "supergroup"}, MigrateFromChatID: -1},
	} {
		t.Run(m.Chat.Type, func(t *testing.T) {
			ctx := t.Context()
			pool := database(t)
			q, s, c := queuedPool(t, pool)
			rid := uuid.New()
			s.Session.Session = conversation.Session{ID: uuid.NewString(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}
			if err := s.Save(ctx, q); err != nil {
				t.Fatal(err)
			}
			if err := delivery.Stage(ctx, q, s.Dialog, delivery.Source{Kind: "message", ID: uuid.New()}, "private answer", true, 1); err != nil {
				t.Fatal(err)
			}
			w := config.Workflow{ID: "ops", AllowedChatIDs: []int64{-1, -100}, InitialContextTokens: 1000}
			in, err := NewInbox(pool, telego.User{ID: 9, Username: "OpsBot"}, []config.Workflow{w}, c)
			if err != nil {
				t.Fatal(err)
			}
			var stopped, dropped int
			in.OnStop = func(id int64, reset bool) {
				if id != s.ID || !reset {
					t.Error(id)
				}
				stopped++
			}
			in.OnMigration = func(bot, chat int64) {
				if bot != 9 || chat != -1 {
					t.Error(bot, chat)
				}
				dropped++
			}
			var log bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(before)
			sender := &telego.User{ID: 12345678}
			cmd := &telego.Message{MessageID: 5, Chat: telego.Chat{ID: -1, Type: "group"}, From: sender, Text: "/id", Entities: []telego.MessageEntity{{Type: "bot_command", Length: 3}}}
			fresh := &telego.Message{MessageID: 1, Chat: telego.Chat{ID: -100, Type: "supergroup"}, From: sender, Text: "private text"}
			updates := []telego.Update{{UpdateID: 1, Message: cmd}, {UpdateID: 2, Message: fresh}, {UpdateID: 3, Message: m}}
			for range 2 {
				err := in.Accept(ctx, updates, telegram.Cursor{Offset: 4, LastUpdate: time.Now()})
				replies, readErr := q.ReplyHeads(ctx)
				if err != nil || readErr != nil || len(replies) != 0 || stopped != 1 || dropped != 1 {
					t.Fatal(err, replies, stopped, dropped)
				}
			}
			// Telegram may also send the corresponding event on a later page.
			in, err = NewInbox(pool, telego.User{ID: 9, Username: "OpsBot"}, []config.Workflow{w}, c)
			if err != nil {
				t.Fatal(err)
			}
			late := &telego.Message{MessageID: 6, From: sender, Chat: cmd.Chat, Text: "late"}
			if err := in.Accept(ctx, []telego.Update{{UpdateID: 4, Message: late}}, telegram.Cursor{Offset: 5, LastUpdate: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if rows, err := q.TriggerPage(ctx, db.TriggerPageParams{DialogID: s.ID}); err != nil || len(rows) > 0 {
				t.Fatal("retired chat admitted a delayed trigger", err)
			}
			peer := &telego.Message{Chat: cmd.Chat, MigrateToChatID: -100}
			if m.MigrateToChatID != 0 {
				peer = &telego.Message{Chat: fresh.Chat, MigrateFromChatID: -1}
			}
			if err := in.Accept(ctx, []telego.Update{{UpdateID: 5, Message: peer}}, telegram.Cursor{Offset: 6, LastUpdate: time.Now()}); err != nil || stopped != 1 {
				t.Fatal(err, stopped)
			}
			old, err := q.LockDialogByID(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			state, err := Load(old)
			if err != nil || state.Active() || state.Cancel == nil || state.Cancel.Operation.RunID != rid || state.LastSeq != 0 || state.Generation != 2 {
				t.Fatal(state, err)
			}
			if parts, err := q.DueParts(ctx, 10); err != nil || len(parts) != 0 {
				t.Fatal(parts, err)
			}
			var oldMessages, newMessages, parts int
			if err := pool.QueryRow(ctx, "SELECT count(*) FILTER(WHERE chat_id=-1),count(*) FILTER(WHERE chat_id=-100),(SELECT count(*) FROM deliveries) FROM messages JOIN dialogs ON dialogs.id=messages.dialog_id").Scan(&oldMessages, &newMessages, &parts); err != nil || oldMessages != 0 || newMessages != 1 || parts != 0 {
				t.Fatal(err, oldMessages, newMessages, parts)
			}
			out := log.String()
			if strings.Contains(out, "private") || strings.Contains(out, "12345678") || !strings.Contains(out, `"old_chat_id":-1,"new_chat_id":-100`) {
				t.Fatal(out)
			}
		})
	}
	if _, _, ok := migration(&telego.Message{Chat: telego.Chat{ID: 55, Type: "private"}, MigrateToChatID: -1}); ok {
		t.Fatal("private migration")
	}
}

func TestDeniedCommandLog(t *testing.T) {
	pool := database(t)
	_, _, c := queuedPool(t, pool)
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(before)
	w := config.Workflow{ID: "ops", AllowedTopics: []config.Topic{{ChatID: -1, TopicID: 25}}, AllowedUserIDs: []int64{12}}
	in, err := NewInbox(pool, telego.User{ID: 9, Username: "OpsBot"}, []config.Workflow{w}, c)
	if err != nil {
		t.Fatal(err)
	}
	m := &telego.Message{MessageID: 1, MessageThreadID: 25, IsTopicMessage: true, Chat: telego.Chat{ID: -1, Type: "supergroup", IsForum: true}, From: &telego.User{ID: 5}, Text: "/new", Entities: []telego.MessageEntity{{Type: "bot_command", Length: 4}}}
	if err := in.Accept(t.Context(), []telego.Update{{UpdateID: 1, Message: m}}, telegram.Cursor{Offset: 2, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"reason":"command_denied"`, `"topic_id":25`, `"workflow":"ops"`} {
		if !strings.Contains(log.String(), field) {
			t.Fatal(log.String())
		}
	}
}
