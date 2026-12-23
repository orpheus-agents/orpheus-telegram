package telegram

import (
	"slices"
	"testing"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

var bot = telego.User{ID: 99, Username: "OpsBot", IsBot: true}

func router(t *testing.T) *Router {
	t.Helper()
	r, err := NewRouter(bot, []config.Workflow{
		{ID: "ops", DirectMessages: true, AllowedUserIDs: []int64{1}, AllowedChatIDs: []int64{-1}, StartOnMention: true, TriggerNames: []string{"Орфей", "ops+"}, TriggerNameRegex: "ops-[0-9]+"},
		{ID: "all", AllowedTopics: []config.Topic{{ChatID: -1, TopicID: 42}}, AllowedUserIDs: []int64{2}, TriggerBotIDs: []int64{3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func message(text string) *telego.Message {
	return &telego.Message{MessageID: 10, Chat: telego.Chat{ID: -1, Type: "supergroup"}, From: &telego.User{ID: 1}, Text: text}
}

func entity(kind string, start, size int) telego.MessageEntity {
	return telego.MessageEntity{Type: kind, Offset: start, Length: size}
}

func TestTriggers(t *testing.T) {
	r := router(t)
	for _, tc := range []struct {
		text   string
		action Action
	}{
		{" ОрФЕЙ, проверь", Invoke}, {"Орфейка", Collect}, {"Орфей.example", Collect}, {"a\nОрфей", Collect}, {"ops+!", Invoke}, {"OPS-42", Invoke}, {"ops-42abc", Collect}, {"talk", Collect},
	} {
		if d := r.Decide(message(tc.text), false); d.Action != tc.action {
			t.Errorf("%q: %+v", tc.text, d)
		}
	}
	m := message("🚀 @opsbot #fast")
	m.Entities = []telego.MessageEntity{entity("mention", 3, 7), entity("hashtag", 11, 5)}
	if d := r.Decide(m, true); d.Action != Invoke || !slices.Equal(d.Tags, []string{"fast"}) {
		t.Fatalf("UTF-16: %+v", d)
	}
	m.Document = &telego.Document{}
	m.Caption, m.CaptionEntities, m.Text, m.Entities = m.Text, m.Entities, "", nil
	if d := r.Decide(m, false); d.Action != Invoke || !slices.Equal(d.Tags, []string{"fast"}) {
		t.Fatalf("caption: %+v", d)
	}
	m.From.ID = 2
	if d := r.Decide(m, false); d.Action != Collect || d.Workflow != "ops" || len(d.Tags) != 0 {
		t.Fatal(d)
	}
}

func TestExcludedSpans(t *testing.T) {
	r := router(t)
	for _, kind := range []string{"blockquote", "expandable_blockquote", "code", "pre"} {
		m := message("Орфей, @OpsBot #fast")
		m.Entities = []telego.MessageEntity{entity("mention", 7, 7), entity("hashtag", 15, 5), entity(kind, 0, 20)}
		if d := r.Decide(m, false); d.Action != Collect {
			t.Errorf("%s: %+v", kind, d)
		}
		m.ReplyToMessage = &telego.Message{From: &bot}
		if d := r.Decide(m, false); d.Action != Invoke || len(d.Tags) > 0 {
			t.Errorf("reply: %+v", d)
		}
	}
	m := message("@OpsBot")
	m.Entities = []telego.MessageEntity{entity("mention", 0, 999)}
	if r.Decide(m, false).Action != Collect {
		t.Fatal("invalid offset")
	}
}

func TestTopicsAndSenders(t *testing.T) {
	r := router(t)
	m := message("plain")
	m.MessageThreadID = 42
	if d := r.Decide(m, false); d.Workflow != "ops" || d.Topic.TopicID != 0 || d.Action != Collect {
		t.Fatal(d)
	}
	m.IsTopicMessage = true
	if d := r.Decide(m, false); d.Workflow != "all" || d.Action != Collect {
		t.Fatal(d)
	}
	m.From = &telego.User{ID: 3, IsBot: true}
	if r.Decide(m, false).Action != Invoke {
		t.Fatal("allowed bot")
	}
	m.SenderChat = &telego.Chat{ID: -2}
	if d := r.Decide(m, false); d.Action != Collect || d.Sender.ID != 0 {
		t.Fatal(d)
	}
	m.From = &bot
	if r.Decide(m, false).Action != Ignore {
		t.Fatal("self")
	}
	m = message("plain")
	m.Chat = telego.Chat{ID: 1, Type: "private"}
	if r.Decide(m, false).Action != Invoke {
		t.Fatal("private")
	}
}

func TestCommands(t *testing.T) {
	r := router(t)
	for _, tc := range []struct {
		cmd  string
		user int64
		want string
	}{
		{"/id@OpsBot", 2, "/id"}, {"/stop", 2, ""}, {"/new@other", 1, ""}, {"/new@OPSBOT", 1, "/new"}, {"/help", 1, "/help"}, {"/status", 1, "/status"}, {"/stop", 1, "/stop"}, {"/unknown", 1, ""},
	} {
		m := message(tc.cmd)
		m.Entities = []telego.MessageEntity{entity("bot_command", 0, len(tc.cmd))}
		m.From.ID = tc.user
		if d := r.Decide(m, false); d.Command != tc.want || (d.Action == Command) != (tc.want != "") {
			t.Errorf("%s: %+v", tc.cmd, d)
		}
		if r.Decide(m, true).Action != Ignore {
			t.Fatal("edit ran command")
		}
		m.ForwardOrigin = &telego.MessageOriginHiddenUser{}
		if r.Decide(m, false).Action != Collect {
			t.Fatal("forwarded command")
		}
	}
	m := message("/id")
	m.Entities = []telego.MessageEntity{entity("bot_command", 0, 3)}
	for _, chat := range []telego.Chat{{ID: -3, Type: "group"}, {ID: 2, Type: "private"}} {
		m.From.ID = 2
		m.Chat = chat
		if d := r.Decide(m, false); d.Action != Command || d.Command != "/id" || d.Workflow != "" {
			t.Fatal(d)
		}
	}
}

func TestMedia(t *testing.T) {
	r := router(t)
	m := message("")
	m.Voice = &telego.Voice{}
	if r.Decide(m, false).Action != Ignore {
		t.Fatal("background voice")
	}
	m.ReplyToMessage = &telego.Message{From: &bot}
	if r.Decide(m, false).Action != UnsupportedVoice {
		t.Fatal("voice reply")
	}
	m.Voice = nil
	m.Document = &telego.Document{}
	if r.Decide(m, false).Action != Invoke {
		t.Fatal("file reply")
	}
	m.Animation = &telego.Animation{}
	if r.Decide(m, false).Action != Ignore {
		t.Fatal("animation with document")
	}
}

func TestGeneralAndCrossTopicReplies(t *testing.T) {
	r, err := NewRouter(bot, []config.Workflow{
		{ID: "group", AllowedChatIDs: []int64{-1}, AllowedUserIDs: []int64{1}, StartOnMention: true},
		{ID: "general", AllowedTopics: []config.Topic{{ChatID: -1, TopicID: 1}}, AllowedUserIDs: []int64{2}, StartOnMention: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := message("plain")
	m.Chat.IsForum = true
	m.MessageThreadID = 19
	m.ExternalReply = &telego.ExternalReplyInfo{Chat: &telego.Chat{ID: -1}, Origin: &telego.MessageOriginUser{SenderUser: bot}}
	if d := r.Decide(m, false); d.Workflow != "general" || d.Topic.TopicID != 1 || d.Action != Collect {
		t.Fatal(d)
	}
	m.From.ID = 2
	if d := r.Decide(m, false); d.Action != Invoke {
		t.Fatal(d)
	}
	m.ExternalReply.Chat.ID = -2
	if d := r.Decide(m, false); d.Action != Collect {
		t.Fatal(d)
	}
	m.IsTopicMessage = true
	m.ExternalReply = nil
	m.From.ID = 1
	m.ReplyToMessage = &telego.Message{MessageID: 19, From: &bot, ForumTopicCreated: &telego.ForumTopicCreated{}}
	if d := r.Decide(m, false); d.Workflow != "group" || d.Action != Collect {
		t.Fatal(d)
	}
	m.ReplyToMessage = &telego.Message{MessageID: 20, From: &bot}
	if d := r.Decide(m, false); d.Action != Invoke {
		t.Fatal(d)
	}
}

func TestNameAlternatives(t *testing.T) {
	for _, names := range [][]string{{"Hey Orpheus", "Hey"}, {"Hey", "Hey Orpheus"}} {
		r, err := NewRouter(bot, []config.Workflow{{ID: "test", AllowedChatIDs: []int64{-1}, StartOnMention: true, TriggerNames: names, TriggerNameRegex: "(?-i:OPS)"}})
		if err != nil {
			t.Fatal(err)
		}
		m := message("Hey Orpheus, investigate")
		m.Entities = []telego.MessageEntity{entity("code", 4, 7)}
		if d := r.Decide(m, false); d.Action != Invoke {
			t.Fatal(d)
		}
		if r.Decide(message("ops"), false).Action != Collect || r.Decide(message("OPS"), false).Action != Invoke {
			t.Fatal("inline case flag ignored")
		}
	}
}

func TestReplyAddressee(t *testing.T) {
	r := router(t)
	for _, tc := range []struct {
		text     string
		entities []telego.MessageEntity
		want     Action
	}{
		{" @ivan hi", []telego.MessageEntity{entity("mention", 1, 5)}, Collect},
		{"@ivan @OpsBot", []telego.MessageEntity{entity("mention", 0, 5), entity("mention", 6, 7)}, Invoke},
		{"thanks @ivan", []telego.MessageEntity{entity("mention", 7, 5)}, Invoke},
		{"Орфей", []telego.MessageEntity{{Type: "text_mention", Length: 5, User: &telego.User{ID: 5}}}, Collect},
		{"Орфей @OpsBot", []telego.MessageEntity{{Type: "text_mention", Length: 5, User: &telego.User{ID: 5}}, entity("mention", 6, 7)}, Invoke},
		{"Ivan", []telego.MessageEntity{{Type: "text_mention", Length: 4, User: &telego.User{ID: 5}}}, Collect},
		{"@ivan", []telego.MessageEntity{entity("mention", 0, 5), entity("code", 0, 5)}, Invoke},
	} {
		m := message(tc.text)
		m.Entities = tc.entities
		m.ReplyToMessage = &telego.Message{MessageID: 2, Chat: m.Chat, From: &bot, Text: "/new #ops"}
		if d := r.Decide(m, false); d.Action != tc.want || d.Quote == nil || d.Quote.Text != "/new #ops" || len(d.Tags) > 0 {
			t.Fatal(tc, d)
		}
	}
}

func TestBotRoles(t *testing.T) {
	r, err := NewRouter(bot, []config.Workflow{{ID: "test", AllowedChatIDs: []int64{-1}, TriggerBotIDs: []int64{3}, ContextBotIDs: []int64{4}}})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]Action{3: Invoke, 4: Collect, 5: Ignore} {
		m := message("check")
		m.From = &telego.User{ID: id, IsBot: true}
		if d := r.Decide(m, false); d.Action != want {
			t.Fatal(id, d)
		}
		for _, cmd := range []string{"/id", "/new", "/stop", "/help", "/status"} {
			m.Text = cmd
			m.Entities = []telego.MessageEntity{entity("bot_command", 0, len(cmd))}
			if d := r.Decide(m, false); d.Action != Ignore {
				t.Fatal(id, d)
			}
		}
	}
}

func TestDeniedGroupInvocation(t *testing.T) {
	r := router(t)
	check := func(m *telego.Message, reason string) {
		t.Helper()
		if d := r.Decide(m, false); d.Reason != reason || d.Action != Collect {
			t.Fatalf("want context with %q, got %+v", reason, d)
		}
	}
	m := message("Орфей, проверь")
	m.From.ID = 42
	check(m, UserNotAllowed)
	m.Text = "discussion"
	check(m, "context_only")
	m.ReplyToMessage = &telego.Message{From: &bot}
	check(m, UserNotAllowed)
	m.Text = "@other"
	m.Entities = []telego.MessageEntity{entity("mention", 0, 6)}
	check(m, "context_only")
	m.Text = "@OpsBot"
	m.Entities = []telego.MessageEntity{entity("mention", 0, 7)}
	m.ReplyToMessage = nil
	check(m, UserNotAllowed)
	m.SenderChat = &telego.Chat{ID: -1}
	check(m, "context_only")
}

func TestDeniedGroupMedia(t *testing.T) {
	r := router(t)
	m := message("")
	m.From.ID = 42
	m.Voice = &telego.Voice{}
	m.ReplyToMessage = &telego.Message{From: &bot}
	if d := r.Decide(m, false); d.Reason != UserNotAllowed || d.Action != Ignore {
		t.Fatal(d)
	}
	m.ReplyToMessage = nil
	if d := r.Decide(m, false); d.Reason != "voice" || d.Action != Ignore {
		t.Fatal(d)
	}
	m.Voice = nil
	m.Animation, m.Document = &telego.Animation{}, &telego.Document{}
	m.Caption = "background"
	if d := r.Decide(m, false); d.Reason != "unsupported_content" || d.Action != Ignore {
		t.Fatal(d)
	}
	m.Caption, m.CaptionEntities = "@OpsBot check", []telego.MessageEntity{entity("mention", 0, 7)}
	if d := r.Decide(m, false); d.Reason != UserNotAllowed || d.Action != Collect {
		t.Fatal(d)
	}
	if c := Extract(m, config.Files{}); c.Text != m.Caption || c.File != nil {
		t.Fatal(c)
	}
}

func TestVoiceAccess(t *testing.T) {
	for _, mode := range []string{"disabled", "addressed", "allowed", "all"} {
		topic := config.Topic{ChatID: -1, TopicID: 42}
		r, err := NewRouter(bot, []config.Workflow{
			{ID: "ops", Voice: config.Voice{Mode: mode}, AllowedUserIDs: []int64{1}, AllowedChatIDs: []int64{-1}, DirectMessages: true},
			{ID: "topic", Voice: config.Voice{Mode: "allowed"}, AllowedUserIDs: []int64{2}, AllowedTopics: []config.Topic{topic}},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []int64{1, 2} {
			selected, allowed := r.VoiceAccess("topic", topic, config.Sender{ID: id}, false)
			if selected != (id == 2) || allowed != (id == 2) {
				t.Fatal(mode, id, selected, allowed)
			}
		}
		for _, tc := range []struct {
			id, chat, topic              int64
			addressed, selected, allowed bool
		}{
			{1, 1, 7, true, true, true}, {2, 2, 0, true, false, false}, {1, -1, 42, true, false, false},
			{1, -1, 0, true, true, true}, {1, -1, 0, false, mode != "addressed", mode != "addressed"},
			{2, -1, 0, true, mode == "all", false}, {2, -1, 0, false, mode == "all", false},
			{0, -1, 0, false, false, false}, {99, -1, 0, true, false, false},
		} {
			got, invoke := r.VoiceAccess("ops", config.Topic{ChatID: tc.chat, TopicID: tc.topic}, config.Sender{ID: tc.id}, tc.addressed)
			if got != (mode != "disabled" && tc.selected) || invoke != (mode != "disabled" && tc.allowed) {
				t.Error(mode, tc, got, invoke)
			}
		}
		for _, sender := range []config.Sender{{ID: 1, IsBot: true}, {ID: 1, OnBehalfOfChat: true}} {
			if ok, _ := r.VoiceAccess("ops", config.Topic{ChatID: -1}, sender, true); ok {
				t.Error(mode, sender)
			}
		}
	}
}

func TestVoiceTrigger(t *testing.T) {
	r := router(t)
	for _, tc := range []struct {
		text                       string
		addressed, forwarded, want bool
	}{
		{"ОРФЕЙ, проверь", false, false, true}, {"ops-42!", false, false, true}, {"Орфейка", false, false, false}, {"там Орфей", false, false, false}, {"так\nОрфей", false, false, false}, {"Орфей", false, true, false}, {"/new #fast", false, false, false}, {"привет", true, true, true},
	} {
		if r.VoiceTrigger("ops", tc.text, tc.addressed, tc.forwarded) != tc.want {
			t.Error(tc)
		}
	}
	if !r.VoiceTrigger("all", "hello", false, false) {
		t.Error("start_on_mention false")
	}
}
