package dialog

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

func voiceMessage(id int, author int64) *telego.Message {
	return &telego.Message{MessageID: id, Date: time.Now().Unix(), Chat: telego.Chat{ID: -1, Type: "supergroup"}, From: &telego.User{ID: author}, Voice: &telego.Voice{Duration: 10, FileID: "file", FileSize: 4}}
}
func acceptMessage(t *testing.T, in *Inbox, m *telego.Message) {
	t.Helper()
	if err := in.Accept(t.Context(), []telego.Update{{UpdateID: m.MessageID, Message: m}}, telegram.Cursor{Offset: int64(m.MessageID) + 1, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
}
func voiceRow(t *testing.T, x *Executor, m *telego.Message) db.Dialog {
	t.Helper()
	row, err := db.New(x.DB).LockDialog(t.Context(), db.LockDialogParams{BotID: 99, Workflow: "ops", ChatID: m.Chat.ID, TopicID: int64(m.MessageThreadID)})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestVoiceBeforeQuestion(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		author int64
		want   int
	}{{"allowed", 7, 1}, {"allowed", 8, 0}, {"all", 8, 1}, {"addressed", 7, 0}} {
		x, in, d := voiceFixture(t, tc.mode)
		ctx := t.Context()
		x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) { return "Релиз в пятницу", nil }
		m := voiceMessage(1, tc.author)
		acceptMessage(t, in, m)
		acceptMessage(t, in, m)
		next := voiceMessage(2, 7)
		next.Voice, next.Text = nil, "Орфей, когда релиз?"
		acceptMessage(t, in, next)
		if err := Recover(ctx, x.DB, func(int64) *Executor { return x }); err != nil {
			t.Fatal(err)
		}
		cursor, err := in.Cursor(ctx)
		if err != nil || cursor.Offset != 3 || d.calls != 0 {
			t.Fatal(cursor, err, d.calls)
		}
		row := voiceRow(t, x, m)
		if tc.want > 0 {
			pending, err := db.New(x.DB).FirstVoice(ctx, row.ID)
			if err != nil || pending.TelegramMessageID != 1 {
				t.Fatal(pending, err)
			}
			if _, err := x.Step(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
		}
		s, err := Load(voiceRow(t, x, m))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Plan(ctx, db.New(x.DB), x.Policies["ops"], time.Now()); err != nil || s.Submit == nil {
			t.Fatal(err)
		}
		body := string(s.Submit.Operation.Body)
		if d.calls != tc.want || strings.Count(body, "Релиз в пятницу") != tc.want || !strings.Contains(body, next.Text) || tc.want > 0 && (strings.Index(body, "Релиз в пятницу") >= strings.Index(body, next.Text) || !strings.Contains(body, "source: voice") || !strings.Contains(body, "role: discussion") || !strings.Contains(body, "duration_seconds: 10")) {
			t.Fatal(tc, d.calls)
		}
	}
}

func TestVoiceControlDuringDownload(t *testing.T) {
	for _, cmd := range []string{"/stop", "/new"} {
		x, in, _ := voiceFixture(t, "allowed")
		m := voiceMessage(1, 7)
		acceptMessage(t, in, m)
		row := voiceRow(t, x, m)
		x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) {
			stop := voiceMessage(2, 7)
			stop.Voice, stop.Text = nil, cmd
			stop.Entities = []telego.MessageEntity{{Type: "bot_command", Length: len(cmd)}}
			acceptMessage(t, in, stop)
			return "Орфей, поздно", nil
		}
		if _, err := x.Step(t.Context(), row.ID); err != nil {
			t.Fatal(err)
		}
		rows, err := db.New(x.DB).RecentMessages(t.Context(), db.RecentMessagesParams{DialogID: row.ID, Through: 2})
		if err != nil || len(rows) != 0 {
			t.Fatal(cmd, rows, err)
		}
	}
}

func TestVoicePrivateFollowup(t *testing.T) {
	x, in, _ := voiceFixture(t, "addressed")
	m := voiceMessage(1, 7)
	m.Chat = telego.Chat{ID: 7, Type: "private"}
	m.IsTopicMessage, m.MessageThreadID = true, 9
	acceptMessage(t, in, m)
	x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) { return "/new #fast", nil }
	s, err := x.Step(t.Context(), voiceRow(t, x, m).ID)
	if err != nil {
		t.Fatal(err)
	}
	p := x.Policies["ops"]
	s.Session = Snapshot{ID: uuid.NewString(), Revision: p.Revision, Target: config.TagTarget{Profile: "default", SandboxTemplate: "linux"}, MaxTokens: 1000}
	s.Session.Latest.ID, s.Session.Latest.Status = uuid.NewString(), "running"
	b, err := s.Plan(t.Context(), db.New(x.DB), p, time.Now())
	if err != nil || s.Submit == nil || s.Submit.Import != nil || len(b.Tags) > 0 || s.Submit.Operation.RunID == uuid.Nil || !strings.Contains(string(s.Submit.Operation.Body), "/new #fast") {
		t.Fatal(err, b)
	}
}

func TestEditedVoiceCommandWithdrawsAddress(t *testing.T) {
	ctx := t.Context()
	x, in, d := voiceFixture(t, "addressed")
	m := voiceMessage(1, 7)
	m.Caption = "Орфей, first"
	acceptMessage(t, in, m)
	m.Caption = "/help"
	m.CaptionEntities = []telego.MessageEntity{{Type: "bot_command", Length: 5}}
	if err := in.Accept(ctx, []telego.Update{{UpdateID: 2, EditedMessage: m}}, telegram.Cursor{Offset: 3, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	row := voiceRow(t, x, m)
	if _, err := x.Step(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := db.New(x.DB).RecentMessages(ctx, db.RecentMessagesParams{DialogID: row.ID, Through: 2})
	if err != nil || d.calls != 0 || len(rows) > 0 && rows[0].IsTrigger {
		t.Fatal(rows, d.calls, err)
	}
}

func TestVoiceCaptionTag(t *testing.T) {
	ctx := t.Context()
	x, in, _ := voiceFixture(t, "allowed")
	m := voiceMessage(1, 7)
	m.Caption = "#fast"
	m.CaptionEntities = []telego.MessageEntity{{Type: "hashtag", Length: 5}}
	acceptMessage(t, in, m)
	s, err := x.Step(ctx, voiceRow(t, x, m).ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Plan(ctx, db.New(x.DB), x.Policies["ops"], time.Now())
	if err != nil || len(b.Tags) != 1 || b.Tags[0] != "fast" {
		t.Fatal(b, err)
	}
}

func TestVoiceQuote(t *testing.T) {
	for _, mode := range []string{"addressed", "all"} {
		x, in, d := voiceFixture(t, mode)
		ctx := t.Context()
		orig := voiceMessage(1, 8)
		orig.From.FirstName = "Colleague"
		acceptMessage(t, in, orig)
		question := voiceMessage(2, 7)
		question.Voice, question.Text, question.ReplyToMessage = nil, "Орфей, разберись", orig
		acceptMessage(t, in, question)
		text := strings.Repeat("x", 1300) + " /new #fast"
		x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) { return text, nil }
		row := voiceRow(t, x, question)
		if mode == "all" {
			if _, err := x.Step(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
		}
		s, err := x.Step(ctx, row.ID)
		if err != nil || d.calls != 1 {
			t.Fatal(err, d.calls)
		}
		q := db.New(x.DB)
		p := x.Policies["ops"]
		if _, err = s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil {
			t.Fatal(err)
		}
		body := string(s.Submit.Operation.Body)
		if strings.Count(body, text) != 1 || !strings.Contains(body, "Colleague") || !strings.Contains(body, "sender_id: 8") || !strings.Contains(body, "sender_id: 7") || !strings.Contains(body, question.Text) {
			t.Fatal(mode)
		}
		s.Submit = nil
		p.Workflow.InitialContextTokens = 96
		if _, err = s.Plan(ctx, q, p, time.Now()); err == nil || s.Submit != nil {
			t.Fatal("dropped mandatory voice")
		}
	}
}

func TestVoiceQuoteAuthorization(t *testing.T) {
	_, in, _ := voiceFixture(t, "addressed")
	for _, name := range []string{"other topic", "bot", "anonymous", "unauthorized", "ordinary reply", "nested"} {
		m := voiceMessage(2, 7)
		m.Voice, m.Text = nil, "Орфей, разбери"
		reply := voiceMessage(1, 8)
		m.ReplyToMessage = reply
		switch name {
		case "other topic":
			reply.IsTopicMessage, reply.MessageThreadID = true, 3
		case "bot":
			reply.From.IsBot = true
		case "anonymous":
			reply.SenderChat = &telego.Chat{ID: -2}
		case "unauthorized":
			m.From.ID = 8
		case "ordinary reply":
			m.Text = "хорошо"
		case "nested":
			reply.Voice = nil
			reply.ReplyToMessage = voiceMessage(3, 8)
		}
		if in.Router().Decide(m, false).QuoteVoice {
			t.Error(name)
		}
	}
}

func TestVoiceFailureVisibility(t *testing.T) {
	for _, tc := range []struct {
		name          string
		author        int64
		reply, notice bool
	}{
		{"background", 7, false, false}, {"reply", 7, true, true}, {"context only", 8, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, in, _ := voiceFixture(t, "all")
			m := voiceMessage(1, tc.author)
			if tc.reply {
				m.ReplyToMessage = &telego.Message{MessageID: 40, Chat: m.Chat, From: &telego.User{ID: 99, IsBot: true}}
			}
			acceptMessage(t, in, m)
			x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) { return "", context.DeadlineExceeded }
			row := voiceRow(t, x, m)
			if _, err := x.Step(t.Context(), row.ID); err != nil {
				t.Fatal(err)
			}
			var notice, trigger bool
			err := x.DB.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM deliveries WHERE dialog_id=$1), EXISTS (SELECT 1 FROM messages WHERE dialog_id=$1 AND (is_trigger OR pending_voice IS NOT NULL))", row.ID).Scan(&notice, &trigger)
			if err != nil || notice != tc.notice || trigger {
				t.Fatal(notice, trigger, err)
			}
		})
	}
}

func TestVoiceEditAndIndependentDialog(t *testing.T) {
	x, in, _ := voiceFixture(t, "allowed")
	m := voiceMessage(1, 7)
	acceptMessage(t, in, m)
	other := voiceMessage(2, 7)
	other.IsTopicMessage, other.MessageThreadID = true, 9
	other.Text, other.Voice = "Орфей, привет", nil
	acceptMessage(t, in, other)
	ctx := t.Context()
	x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) {
		s, err := Load(voiceRow(t, x, other))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Plan(ctx, db.New(x.DB), x.Policies["ops"], time.Now()); err != nil || s.Submit == nil {
			t.Fatal("unrelated topic blocked", err)
		}
		m.Caption = "Орфей, важно"
		if err = in.Accept(ctx, []telego.Update{{UpdateID: 3, EditedMessage: m}}, telegram.Cursor{Offset: 4, LastUpdate: time.Now()}); err != nil {
			t.Fatal(err)
		}
		return "obsolete", nil
	}
	id := voiceRow(t, x, m).ID
	if _, err := x.Step(ctx, id); err != nil {
		t.Fatal(err)
	}
	x.Voice.Transcribe = func(context.Context, []byte, func(bool)) (string, error) { return "latest", nil }
	if _, err := x.Step(ctx, id); err != nil {
		t.Fatal(err)
	}
	row, err := db.New(x.DB).MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: id, TelegramMessageID: 1})
	if err != nil || row.Body != "Орфей, важно\nlatest" || !row.IsTrigger {
		t.Fatal(err, row)
	}
}

func TestVoiceQuoteEveryMessage(t *testing.T) {
	x, _, _ := voiceFixture(t, "addressed")
	w := x.Policies["ops"].Workflow
	w.StartOnMention = false
	r, err := telegram.NewRouter(telego.User{ID: 99, IsBot: true, Username: "OpsBot"}, []config.Workflow{w})
	if err != nil {
		t.Fatal(err)
	}
	m := voiceMessage(2, 7)
	m.Voice, m.Text, m.ReplyToMessage = nil, "Summarize this", voiceMessage(1, 8)
	if d := r.Decide(m, false); !d.QuoteVoice || !d.Addressed {
		t.Fatal(d)
	}
}
