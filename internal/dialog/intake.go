package dialog

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

type Inbox struct {
	OnMigration func(int64, int64)
	OnStop      func(int64, bool)
	pool        *pgxpool.Pool
	botID       int64
	router      *telegram.Router
	flows       map[string]config.Workflow
	catalog     *localize.Catalog
}

func NewInbox(pool *pgxpool.Pool, bot telego.User, workflows []config.Workflow, catalog *localize.Catalog) (*Inbox, error) {
	r, err := telegram.NewRouter(bot, workflows)
	if err != nil {
		return nil, err
	}
	in := &Inbox{pool: pool, botID: bot.ID, router: r, flows: make(map[string]config.Workflow), catalog: catalog}
	for _, w := range workflows {
		in.flows[w.ID] = w
	}
	return in, nil
}

func (in *Inbox) Router() *telegram.Router { return in.router }

func (in *Inbox) Cursor(ctx context.Context) (telegram.Cursor, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, err := db.New(in.pool).BotCursor(ctx, in.botID)
	if errors.Is(err, pgx.ErrNoRows) {
		return telegram.Cursor{}, nil
	}
	if err != nil || b.NextOffset == nil {
		return telegram.Cursor{}, err
	}
	return telegram.Cursor{Offset: *b.NextOffset, LastUpdate: *b.LastUpdateAt}, nil
}

// Accept applies exactly one page from this bot's single poller. Commands
// can be answered only once the cursor and dialog changes commit together.
func (in *Inbox) Accept(ctx context.Context, page []telego.Update, next telegram.Cursor) error {
	if len(page) == 0 {
		return nil
	}
	if next.LastUpdate.IsZero() || next.Offset != int64(page[len(page)-1].UpdateID)+1 {
		return errors.New("invalid Telegram page cursor")
	}
	// Budget the whole page, including pool acquisition and row locks.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dropped := 0
	stops := map[int64]bool{}
	moved := map[int64]int64{}
	err := pgx.BeginFunc(ctx, in.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if err := q.EnsureBot(ctx, in.botID); err != nil {
			return err
		}
		var chats []int64
		for i := range page {
			m := page[i].Message
			if m == nil {
				m = page[i].EditedMessage
			}
			if m != nil && m.Chat.ID < 0 {
				chats = append(chats, m.Chat.ID)
			}
		}
		cursor, err := q.LockCursor(ctx, db.LockCursorParams{BotID: in.botID, PageChats: chats})
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		// Only deduplicate within a live sequence. Telegram may restart
		// numbering after a quiet week, including with a smaller first ID.
		var floor int64
		if cursor.LastUpdateAt != nil {
			at := next.PollAt
			if at.IsZero() {
				at = now
			}
			previous := telegram.Cursor{Offset: *cursor.NextOffset, LastUpdate: *cursor.LastUpdateAt}
			floor = previous.OffsetAt(at)
			if floor >= next.Offset {
				return nil
			}
			if floor == 0 && previous.Offset == next.Offset {
				// A replay of the last unacknowledged page needs a fresh
				// timestamp so the next poll can acknowledge it.
				return q.SaveCursor(ctx, db.SaveCursorParams{BotID: in.botID, NextOffset: &next.Offset, LastUpdateAt: &next.LastUpdate})
			}
		}
		for i := range page {
			u := &page[i]
			if int64(u.UpdateID) < floor {
				continue
			}
			if change := u.MyChatMember; change != nil {
				if err := in.membership(ctx, q, change, now, stops); err != nil {
					return err
				}
				continue
			}
			m := u.Message
			if oldID, newID, ok := migration(m); ok {
				count, err := q.RetireGroup(ctx, db.RetireGroupParams{BotID: in.botID, ChatID: oldID})
				if err != nil {
					return err
				}
				if count == 0 {
					continue
				}
				if err := in.resetGroup(ctx, q, oldID, now, stops); err != nil {
					return err
				}
				moved[oldID] = newID
				continue
			}
			if m == nil {
				m = u.EditedMessage
			}
			if m == nil {
				continue
			}
			edit := u.EditedMessage != nil
			if _, retired := moved[m.Chat.ID]; retired || slices.Contains(cursor.Retired, m.Chat.ID) {
				continue
			}
			d := in.router.Decide(m, edit)
			in.logDecision(ctx, u.UpdateID, m, d)
			if d.Action == telegram.Ignore {
				continue
			}
			key, data, err := in.apply(ctx, q, d, m, edit, now, stops)
			if err != nil {
				return err
			}
			if key != "" {
				text, err := in.catalog.Text(key, data)
				if err != nil {
					return err
				}
				workflow := d.Workflow
				if d.Command == "/id" {
					workflow = "" // Public even if the workflow disappears.
				}
				n, err := q.QueueReply(ctx, db.QueueReplyParams{
					BotID: in.botID, ChatID: d.Topic.ChatID, TopicID: d.Topic.TopicID,
					Workflow: workflow, SenderID: d.Sender.ID, SenderBot: d.Sender.IsBot, Body: text,
				})
				if err != nil {
					return err
				}
				if n == 0 {
					dropped++
				}
			}
		}
		return q.SaveCursor(ctx, db.SaveCursorParams{BotID: in.botID, NextOffset: &next.Offset, LastUpdateAt: &next.LastUpdate})
	})
	if err != nil {
		return err
	}
	if dropped > 0 {
		slog.WarnContext(ctx, "Telegram command reply queue full", "dropped", dropped)
	}
	for oldID, newID := range moved {
		if in.OnMigration != nil {
			in.OnMigration(in.botID, oldID)
		}
		slog.WarnContext(ctx, "Telegram group migrated, configure the new group ID in workflow routes", "bot_id", in.botID, "old_chat_id", oldID, "new_chat_id", newID)
	}
	if in.OnStop != nil {
		for id, reset := range stops {
			in.OnStop(id, reset)
		}
	}
	return nil
}

func (in *Inbox) apply(ctx context.Context, q *db.Queries, d telegram.Decision, m *telego.Message, edit bool, now time.Time, stops map[int64]bool) (localize.Key, localize.Data, error) {
	var data localize.Data
	switch d.Command {
	case "/id":
		return localize.ID, localize.Data{ChatID: d.Topic.ChatID, TopicID: d.Topic.TopicID, UserID: d.Sender.ID}, nil
	case "/help":
		return localize.Help, data, nil
	}
	if d.Action == telegram.UnsupportedVoice {
		return localize.Voice, data, nil
	}
	id := db.LockDialogParams{BotID: in.botID, ChatID: d.Topic.ChatID, TopicID: d.Topic.TopicID, Workflow: d.Workflow}
	if !edit {
		if err := q.EnsureDialog(ctx, db.EnsureDialogParams(id)); err != nil {
			return "", data, err
		}
	}
	row, err := q.LockDialog(ctx, id)
	if edit && errors.Is(err, pgx.ErrNoRows) {
		return "", data, nil
	}
	if err != nil {
		return "", data, err
	}
	s, err := Load(row)
	if err != nil {
		return "", data, err
	}
	var key localize.Key
	w := in.flows[d.Workflow]
	switch d.Command {
	case "/status":
		key, data = s.Status()
		return key, data, nil
	case "/new", "/stop":
		stops[s.ID] = stops[s.ID] || d.Command == "/new"
		key, err = s.Stop(ctx, q, d.Command == "/new", now)
	default:
		input, e := incoming(m, d, w.Files)
		if e != nil {
			return "", data, e
		}
		err = store.Record(ctx, q, &s.Dialog, s.FrozenThrough(), input, edit, now)
	}
	if err != nil {
		return "", data, err
	}
	if s.Submit == nil {
		s.PendingOperation = nil
	}
	if err := store.Prune(ctx, q, s.Dialog, w.InitialContextTokens, now); err != nil {
		return "", data, err
	}
	return key, data, s.Save(ctx, q)
}

func incoming(m *telego.Message, d telegram.Decision, limits config.Files) (db.InsertMessageParams, error) {
	c := telegram.Extract(m, limits)
	// PostgreSQL text and JSONB reject NUL. Do not poison a whole page.
	clean := func(v string) string { return strings.ReplaceAll(v, "\x00", "�") }
	c.Author, c.Text = clean(c.Author), clean(c.Text)
	if c.Origin != nil {
		c.Origin.Name = clean(c.Origin.Name)
	}
	if c.File != nil {
		c.File.Name, c.File.MIME = clean(c.File.Name), clean(c.File.MIME)
	}
	for i := range d.Tags {
		d.Tags[i] = clean(d.Tags[i])
	}
	v := db.InsertMessageParams{TelegramMessageID: int64(m.MessageID), SentAt: time.Unix(m.Date, 0), AuthorName: c.Author, IsBot: d.Sender.IsBot, Body: c.Text, ReplyTo: c.ReplyTo, IsTrigger: d.Action == telegram.Invoke, Tags: d.Tags}
	if d.Sender.ID > 0 {
		v.AuthorID = &d.Sender.ID
	}
	if m.MediaGroupID != "" {
		v.MediaGroupID = &m.MediaGroupID
	}
	var err error
	if d.RecordVoice || d.QuoteVoice {
		voice := m.Voice
		if d.QuoteVoice {
			voice = m.ReplyToMessage.Voice
		}
		v.PendingVoice, err = json.Marshal(recording{Quoted: d.QuoteVoice, FileID: clean(voice.FileID), Seconds: voice.Duration, Size: voice.FileSize, Addressed: d.Addressed})
		if err != nil {
			return v, err
		}
	}
	if d.Quote != nil {
		v.ReplyContext, err = json.Marshal(d.Quote)
		if err != nil {
			return v, err
		}
	}
	if c.Origin != nil {
		v.ForwardOrigin, err = json.Marshal(c.Origin)
		if err != nil {
			return v, err
		}
	}
	if c.File != nil {
		v.Attachments, err = json.Marshal(c.File)
	}
	return v, err
}

func absent(member telego.ChatMember) bool {
	switch m := member.(type) {
	case *telego.ChatMemberLeft, *telego.ChatMemberBanned:
		return true
	case *telego.ChatMemberRestricted:
		return !m.IsMember
	}
	return false
}

func (in *Inbox) membership(ctx context.Context, q *db.Queries, change *telego.ChatMemberUpdated, now time.Time, stops map[int64]bool) error {
	if change.Chat.Type != telego.ChatTypeGroup && change.Chat.Type != telego.ChatTypeSupergroup {
		return nil
	}
	if !absent(change.NewChatMember) && !absent(change.OldChatMember) {
		return nil
	}
	return in.resetGroup(ctx, q, change.Chat.ID, now, stops)
}

func migration(m *telego.Message) (int64, int64, bool) {
	if m == nil || m.Chat.ID >= 0 || m.ForwardOrigin != nil {
		return 0, 0, false
	}
	if m.Chat.Type == telego.ChatTypeGroup && m.MigrateToChatID < 0 && m.MigrateToChatID != m.Chat.ID {
		return m.Chat.ID, m.MigrateToChatID, true
	}
	if m.Chat.Type == telego.ChatTypeSupergroup && m.MigrateFromChatID < 0 && m.MigrateFromChatID != m.Chat.ID {
		return m.MigrateFromChatID, m.Chat.ID, true
	}
	return 0, 0, false
}

func (in *Inbox) resetGroup(ctx context.Context, q *db.Queries, chatID int64, now time.Time, stops map[int64]bool) error {
	if err := q.ClearReplies(ctx, db.ClearRepliesParams{BotID: in.botID, ChatID: chatID}); err != nil {
		return err
	}
	rows, err := q.LockGroup(ctx, db.LockGroupParams{BotID: in.botID, ChatID: chatID})
	if err != nil {
		return err
	}
	for _, row := range rows {
		// The matching migration event may arrive on a later page.
		if row.LastSeq == 0 && len(row.SessionState) == 0 && len(row.PendingOperation) == 0 {
			continue
		}
		s, err := Load(row)
		if err != nil {
			return err
		}
		stops[s.ID] = true
		if _, err := s.Stop(ctx, q, true, now); err != nil {
			return err
		}
		if err := s.Save(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func (in *Inbox) logDecision(ctx context.Context, updateID int, m *telego.Message, d telegram.Decision) {
	level := slog.LevelDebug
	if d.Action == telegram.Invoke || d.Action == telegram.Command || d.Reason == telegram.UserNotAllowed {
		level = slog.LevelInfo
	}
	if !slog.Default().Enabled(ctx, level) {
		return
	}
	attrs := []slog.Attr{
		slog.Int("update_id", updateID), slog.Int64("bot_id", in.botID),
		slog.String("chat_id", telemetry.Chat(m.Chat.ID)), slog.Int64("topic_id", d.Topic.TopicID),
		slog.Int("message_id", m.MessageID), slog.String("workflow", d.Workflow), slog.String("reason", d.Reason),
	}
	if d.Reason == telegram.UserNotAllowed {
		attrs = append(attrs, slog.Int64("user_id", d.Sender.ID))
	}
	slog.LogAttrs(ctx, level, "Telegram routing decision", attrs...)
}
