package dialog

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

func TestPageTransaction(t *testing.T) {
	pool := database(t)
	ctx := t.Context()
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	catalog, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	w := config.Workflow{ID: "ops", AllowedChatIDs: []int64{-1}, AllowedUserIDs: []int64{7}, InitialContextTokens: 1000}
	bot := telego.User{ID: 99, IsBot: true, Username: "OpsBot"}
	inbox, err := NewInbox(pool, bot, []config.Workflow{w}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	chat := telego.Chat{ID: -1, Type: telego.ChatTypeSupergroup, IsForum: true}
	msg := func(id int, who int64, topic int, body string) *telego.Message {
		m := &telego.Message{MessageID: id, From: &telego.User{ID: who}, Chat: chat, MessageThreadID: topic, IsTopicMessage: true, Text: body, Date: 100}
		if strings.HasPrefix(body, "/") {
			m.Entities = []telego.MessageEntity{{Type: telego.EntityTypeBotCommand, Length: len(body)}}
		}
		return m
	}
	id := msg(1, 111, 42, "/id")
	id.Chat.ID = -11
	page := []telego.Update{{UpdateID: 1, Message: id}, {UpdateID: 2, Message: msg(2, 8, 2, "passive")}, {UpdateID: 3, Message: msg(3, 7, 2, "request")}, {UpdateID: 4, Message: msg(4, 7, 3, "other")}}
	cursor := telegram.Cursor{Offset: 5, LastUpdate: time.Now().UTC().Truncate(time.Microsecond)}
	if _, err := pool.Exec(ctx, "ALTER TABLE bots ADD CONSTRAINT force_rollback CHECK (next_offset IS NULL)"); err != nil {
		t.Fatal(err)
	}
	countIDs := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM command_replies WHERE bot_id=99 AND chat_id=-11 AND topic_id=42 AND body LIKE '%111%'").Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if err := inbox.Accept(ctx, page, cursor); err == nil || countIDs() != 0 {
		t.Fatal("rolled back page produced a reply", err)
	}
	if got, err := inbox.Cursor(ctx); err != nil || got.Offset != 0 {
		t.Fatal(got, err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE bots DROP CONSTRAINT force_rollback"); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Accept(ctx, page, cursor); err != nil || countIDs() != 1 {
		t.Fatal("missing id reply", err)
	}
	inbox, err = NewInbox(pool, bot, []config.Workflow{w}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := inbox.Cursor(ctx); err != nil || got.Offset != cursor.Offset || !got.LastUpdate.Equal(cursor.LastUpdate) {
		t.Fatal(got, err)
	}
	check := func(dialogs, messages, triggers int) {
		t.Helper()
		var d, m, n int
		if err := pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM dialogs),count(*),count(*) FILTER(WHERE is_trigger) FROM messages").Scan(&d, &m, &n); err != nil || d != dialogs || m != messages || n != triggers {
			t.Fatal(d, m, n, err)
		}
	}
	check(2, 3, 2)
	if err := inbox.Accept(ctx, page, cursor); err != nil || countIDs() != 1 {
		t.Fatal("replayed commands", err)
	}
	check(2, 3, 2)
	next := func(u telego.Update) {
		t.Helper()
		u.UpdateID = int(cursor.Offset)
		cursor.Offset++
		if err := inbox.Accept(ctx, []telego.Update{u}, cursor); err != nil {
			t.Fatal(err)
		}
	}
	edited := msg(3, 7, 2, "edited\x00")
	edited.ReplyToMessage = msg(2, 8, 2, "quoted\x00")
	next(telego.Update{EditedMessage: edited})
	q := db.New(pool)
	row, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 99, ChatID: -1, TopicID: 2, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: row.ID, TelegramMessageID: 3})
	if err != nil || m.Body != "edited�" || !strings.Contains(string(m.ReplyContext), "quoted�") || strings.Contains(string(m.ReplyContext), "bot_id") {
		t.Fatal(m, err)
	}
	next(telego.Update{Message: msg(5, 8, 2, "/new")})
	check(2, 3, 2)
	var calls int
	inbox.OnStop = func(dialog int64, reset bool) {
		calls++
		var offset, generation int64
		if err := pool.QueryRow(ctx, "SELECT b.next_offset,d.generation FROM bots b JOIN dialogs d ON d.bot_id=b.bot_id WHERE d.id=$1", dialog).Scan(&offset, &generation); err != nil || offset != cursor.Offset || generation != 2 || !reset {
			t.Error(offset, generation, reset, err)
		}
		check(2, 1, 1)
	}
	reset := telego.Update{Message: msg(6, 7, 2, "/new"), UpdateID: int(cursor.Offset)}
	if _, err := pool.Exec(ctx, "ALTER TABLE bots ADD CONSTRAINT reset_rollback CHECK (next_offset < 8)"); err != nil {
		t.Fatal(err)
	}
	failed := cursor
	failed.Offset++
	if err := inbox.Accept(ctx, []telego.Update{reset}, failed); err == nil || calls != 0 {
		t.Fatal(calls, err)
	}
	check(2, 3, 2)
	before, err := q.LockDialogByID(ctx, row.ID)
	if err != nil || before.Generation != 1 {
		t.Fatal(before.Generation, err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE bots DROP CONSTRAINT reset_rollback"); err != nil {
		t.Fatal(err)
	}
	next(reset)
	if calls != 1 {
		t.Fatal(calls)
	}
	inbox.OnStop = nil
	check(2, 1, 1)
	next(telego.Update{MyChatMember: &telego.ChatMemberUpdated{Chat: chat, NewChatMember: &telego.ChatMemberRestricted{IsMember: true}}})
	check(2, 1, 1)
	next(telego.Update{MyChatMember: &telego.ChatMemberUpdated{Chat: chat, NewChatMember: &telego.ChatMemberBanned{}}})
	check(2, 0, 0)
	for _, offset := range []int64{401, 3} {
		if _, err := pool.Exec(ctx, "UPDATE bots SET next_offset=$1,last_update_at=now()+interval '1 hour'", offset); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		before := countIDs()
		err := inbox.Accept(ctx, []telego.Update{{UpdateID: 2, Message: id}}, telegram.Cursor{Offset: 3, PollAt: now, LastUpdate: now})
		if err != nil || (countIDs() == before+1) != (offset == 401) {
			t.Fatal(offset, err, countIDs())
		}
		saved, err := inbox.Cursor(ctx)
		if err != nil || saved.OffsetAt(time.Now()) != 3 {
			t.Fatal(saved, err)
		}
	}
}

func TestWorkflowHistoryBudget(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	catalog, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	w := config.Workflow{ID: "ops", AllowedChatIDs: []int64{-1}, AllowedUserIDs: []int64{7}, InitialContextTokens: 30, StartOnMention: true}
	in, err := NewInbox(pool, telego.User{ID: 99, Username: "OpsBot"}, []config.Workflow{w}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var page []telego.Update
	for id := 1; id <= 5; id++ {
		m := &telego.Message{MessageID: id, Date: now.Unix(), From: &telego.User{ID: 8, FirstName: "B"}, Chat: telego.Chat{ID: -1, Type: telego.ChatTypeGroup}, Text: "x"}
		page = append(page, telego.Update{UpdateID: id, Message: m})
	}
	if err := in.Accept(ctx, page, telegram.Cursor{Offset: 6, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	var first, count int
	if err := pool.QueryRow(ctx, "SELECT min(seq),count(*) FROM messages").Scan(&first, &count); err != nil || count != 2 || first != 4 {
		t.Fatal(first, count, err)
	}
	// An unsent operation protected history when the messages arrived.
	// Stopping it releases that protection in this same transaction.
	if _, err := pool.Exec(ctx, `UPDATE dialogs SET pending_operation='{}'`); err != nil {
		t.Fatal(err)
	}
	incoming := page[0].Message
	incoming.MessageID = 6
	incoming.Text = strings.Repeat("x", 1000)
	next := telegram.Cursor{Offset: 7, LastUpdate: time.Now()}
	if err := in.Accept(ctx, []telego.Update{{UpdateID: 6, Message: incoming}}, next); err != nil {
		t.Fatal(err)
	}
	incoming.MessageID = 7
	incoming.Text = "/stop"
	incoming.From = &telego.User{ID: 7}
	incoming.Entities = []telego.MessageEntity{{Type: telego.EntityTypeBotCommand, Length: 5}}
	next.Offset++
	if err := in.Accept(ctx, []telego.Update{{UpdateID: 7, Message: incoming}}, next); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}

}

func TestQuotedBotIdentity(t *testing.T) {
	v, err := incoming(&telego.Message{MessageID: 2, Text: "question"}, telegram.Decision{Quote: &telegram.Quote{BotID: 55, Text: "earlier"}}, config.Files{})
	if err != nil || !strings.Contains(string(v.ReplyContext), `"bot_id":55`) {
		t.Fatal(string(v.ReplyContext), err)
	}
}

func TestPageLockTimeout(t *testing.T) {
	pool := database(t)
	ctx := t.Context()
	in, err := NewInbox(pool, telego.User{ID: 99, Username: "OpsBot"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := db.New(pool)
	if err := q.EnsureBot(ctx, 99); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT bot_id FROM bots WHERE bot_id=99 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	page := []telego.Update{{UpdateID: 1}}
	next := telegram.Cursor{Offset: 2, LastUpdate: time.Now()}
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	if err := in.Accept(short, page, next); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := in.Cursor(ctx); err != nil || got.Offset != 0 {
		t.Fatal(got, err)
	}
	if err := in.Accept(ctx, page, next); err != nil {
		t.Fatal(err)
	}
	if got, err := in.Cursor(ctx); err != nil || got.Offset != 2 {
		t.Fatal(got, err)
	}
}

func TestDeniedMentionLog(t *testing.T) {
	pool := database(t)
	q, _, catalog := queuedPool(t, pool)
	w := config.Workflow{ID: "ops", AllowedChatIDs: []int64{-2}, AllowedUserIDs: []int64{7}, StartOnMention: true, InitialContextTokens: 1000}
	in, err := NewInbox(pool, telego.User{ID: 9, Username: "OpsBot"}, []config.Workflow{w}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
	defer slog.SetDefault(old)

	m := telego.Message{MessageID: 10, Chat: telego.Chat{ID: -2, Type: "group"}, From: &telego.User{ID: 8, Username: "secret"}, Text: "@OpsBot private", Entities: []telego.MessageEntity{{Type: "mention", Length: 7}}}
	ordinary, dm := m, m
	ordinary.MessageID, ordinary.Text, ordinary.Entities = 11, "discussion", nil
	dm.Chat = telego.Chat{ID: 8, Type: "private"}
	page := []telego.Update{{UpdateID: 1, Message: &m}, {UpdateID: 2, Message: &ordinary}, {UpdateID: 3, Message: &dm}}
	ctx := t.Context()
	if err := in.Accept(ctx, page, telegram.Cursor{Offset: 4, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	log := out.String()
	if strings.Count(log, "\n") != 1 || strings.Contains(log, "secret") || strings.Contains(log, "private") {
		t.Fatal(log)
	}
	for _, field := range []string{`"level":"INFO"`, `"reason":"user_not_allowed"`, `"user_id":8`, `"chat_id":"-2"`, `"message_id":10`, `"workflow":"ops"`} {
		if !strings.Contains(log, field) {
			t.Fatal(log)
		}
	}
	row, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -2, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: row.ID, Through: row.LastSeq})
	if err != nil || len(rows) != 2 || rows[0].IsTrigger || rows[1].IsTrigger {
		t.Fatal(rows, err)
	}
}
