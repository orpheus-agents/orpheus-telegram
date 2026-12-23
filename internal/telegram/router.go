// Package telegram interprets Telegram Bot API messages.
package telegram

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

type Action int

const (
	Ignore Action = iota
	Collect
	Invoke
	Command
	UnsupportedVoice
)

const UserNotAllowed = "user_not_allowed"

type Decision struct {
	QuoteVoice  bool
	RecordVoice bool
	Addressed   bool
	Reason      string
	Quote       *Quote
	Action      Action
	Topic       config.Topic
	Sender      config.Sender
	Workflow    string
	Command     string
	Tags        []string
}

type Router struct {
	bot      telego.User
	routes   *config.Routes
	triggers map[string]trigger
}

type trigger struct {
	voice config.Voice
	every bool
	names []*regexp.Regexp
}

// NewRouter compiles all name patterns once per configuration.
func NewRouter(bot telego.User, workflows []config.Workflow) (*Router, error) {
	routes, err := config.NewRoutes(bot.ID, workflows)
	if err != nil {
		return nil, err
	}
	r := &Router{bot: bot, routes: routes, triggers: make(map[string]trigger)}
	for _, w := range workflows {
		pattern, err := namePattern(w)
		if err != nil {
			return nil, fmt.Errorf("workflow %q: invalid trigger pattern: %w", w.ID, err)
		}
		r.triggers[w.ID] = trigger{voice: w.Voice, every: !w.StartOnMention, names: pattern}
	}
	return r, nil
}

// VoiceAccess separates permission to transcribe from permission to invoke.
// Re-evaluate the exact route when a pending recording survives a restart.
func (r *Router) VoiceAccess(workflow string, topic config.Topic, sender config.Sender, addressed bool) (transcribe, invoke bool) {
	if sender.ID <= 0 || sender.IsBot || sender.OnBehalfOfChat || sender.ID == r.bot.ID || workflow == "" {
		return false, false
	}
	kind := "supergroup"
	if topic.ChatID > 0 {
		kind = "private"
	}
	id, allowed := r.routes.Resolve(kind, topic, sender)
	v := r.triggers[workflow].voice
	if id != workflow || !v.Enabled() {
		return false, false
	}
	if kind == "private" {
		return allowed, allowed
	}
	switch v.Mode {
	case "all":
		return true, allowed
	case "allowed":
		return allowed, allowed
	default:
		return addressed && allowed, addressed && allowed
	}
}

// VoiceTrigger is evaluated only after access checks. Speech never supplies
// Telegram entities, slash commands or profile tags.
func (r *Router) VoiceTrigger(workflow, text string, addressed, forwarded bool) bool {
	t, ok := r.triggers[workflow]
	return ok && (addressed || t.every || !forwarded && parseContent(text, nil, r.bot, t.names).named)
}

func namePattern(w config.Workflow) ([]*regexp.Regexp, error) {
	var parts []string
	for _, name := range w.TriggerNames {
		parts = append(parts, "(?i:"+regexp.QuoteMeta(name)+")")
	}
	if w.TriggerNameRegex != "" {
		expr, err := syntax.Parse(w.TriggerNameRegex, syntax.Perl|syntax.FoldCase)
		if err != nil {
			return nil, err
		}
		parts = append(parts, expr.String())
	}
	// Check each candidate separately. A longer name may overlap code while
	// a shorter name still ends at a valid boundary on the original line.
	var patterns []*regexp.Regexp
	for _, part := range parts {
		re, err := regexp.Compile(`^(` + part + `)(?:[\s\p{Z},:!?…]|\.+[\s\p{Z}]|\.*$)`)
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, re)
	}
	return patterns, nil
}

func replyToBot(m *telego.Message, botID int64) bool {
	if reply := m.ReplyToMessage; reply != nil && reply.From != nil && reply.From.ID == botID && reply.ForumTopicCreated == nil {
		return true
	}
	external := m.ExternalReply
	if external == nil || external.Chat == nil || external.Chat.ID != m.Chat.ID {
		return false
	}
	origin, ok := external.Origin.(*telego.MessageOriginUser)
	return ok && origin != nil && origin.SenderUser.ID == botID
}

// Decide classifies a new message or a known, still editable message.
// Callers retain the original content only for Collect and Invoke.
func (r *Router) Decide(m *telego.Message, edited bool) Decision {
	if m.MessageID <= 0 || m.From != nil && m.From.ID == r.bot.ID {
		return Decision{Reason: "self_or_invalid"}
	}
	switch m.Chat.Type {
	case telego.ChatTypePrivate, telego.ChatTypeGroup, telego.ChatTypeSupergroup:
	default:
		return Decision{Reason: "unsupported_chat"}
	}
	topic, ok := messageTopic(m)
	if !ok {
		return Decision{Reason: "invalid_topic"}
	}
	d := Decision{Topic: topic}
	if m.From != nil {
		d.Sender = config.Sender{ID: m.From.ID, IsBot: m.From.IsBot}
	}
	if m.SenderChat != nil {
		d.Sender = config.Sender{OnBehalfOfChat: true}
	}
	workflow, allowed := r.routes.Resolve(m.Chat.Type, d.Topic, d.Sender)
	d.Workflow = workflow
	text, entities := m.Text, m.Entities
	if text == "" {
		text, entities = m.Caption, m.CaptionEntities
	}
	t := r.triggers[workflow]
	content := parseContent(text, entities, r.bot, t.names)
	if content.command != "" && m.ForwardOrigin == nil && (!edited || m.Voice == nil) {
		if edited || d.Sender.IsBot || d.Sender.OnBehalfOfChat || d.Sender.ID <= 0 {
			d.Reason = "command_sender"
			return d
		}
		cmd, target, addressed := strings.Cut(content.command, "@")
		if addressed && !strings.EqualFold(target, r.bot.Username) {
			d.Reason = "other_bot"
			return d
		}
		switch cmd {
		case "/id":
		case "/help", "/status", "/stop", "/new":
			if !allowed {
				d.Reason = "command_denied"
				return d
			}
		default:
			d.Reason = "unknown_command"
			return d
		}
		d.Action, d.Command = Command, cmd
		d.Reason = "command"
		return d
	}
	if workflow == "" {
		d.Reason = "no_route_or_bot_denied"
		return d
	}
	addressed := m.Chat.Type == telego.ChatTypePrivate || content.mention || content.named || !content.other && replyToBot(m, r.bot.ID)
	denied := !allowed && addressed && m.Chat.Type != telego.ChatTypePrivate && d.Sender.ID > 0 && !d.Sender.IsBot
	switch {
	case m.Voice != nil:
		d.Reason = "voice"
		if selected, _ := r.VoiceAccess(workflow, topic, d.Sender, addressed); selected {
			d.RecordVoice, d.Addressed = true, addressed
			if m.ForwardOrigin == nil {
				d.Tags = content.tags
			}
			d.Action, d.Reason = Collect, "voice_pending"
		} else if edited && t.voice.Enabled() && allowed && !d.Sender.IsBot {
			// An edited caption can withdraw an explicit address before dispatch.
			d.Action = Collect
		} else if !edited && allowed && addressed && !t.voice.Enabled() && !d.Sender.IsBot {
			d.Reason = "voice_notice"
			d.Action = UnsupportedVoice
		}
	case m.Animation != nil || m.Sticker != nil || m.VideoNote != nil:
		d.Reason = "unsupported_content"
	case m.Text == "" && len(m.Photo) == 0 && m.Document == nil && m.Audio == nil && m.Video == nil:
		d.Reason = "unsupported_content"
	case !allowed:
		d.Action, d.Reason = Collect, "context_only"
	case addressed || t.every:
		d.Action, d.Reason, d.Tags = Invoke, "trigger", content.tags
	default:
		d.Action, d.Reason = Collect, "discussion"
	}
	if denied {
		d.Reason = UserNotAllowed
		if m.Caption != "" {
			d.Action = Collect
		}
	}
	if d.Action == Collect || d.Action == Invoke {
		d.Quote = r.quote(m.ReplyToMessage, d.Topic)
		if t.voice.Enabled() && d.Action == Invoke && addressed && !d.Sender.IsBot && m.Text != "" && m.ForwardOrigin == nil && humanVoice(m.ReplyToMessage, topic) {
			reply := m.ReplyToMessage
			d.QuoteVoice, d.Addressed = true, true
			d.Action, d.Reason = Collect, "voice_quote"
			d.Quote = &Quote{Author: strings.ReplaceAll(displayName(*reply.From), "\x00", "�"), Sender: reply.From.ID, Media: "voice"}
		}
	}
	return d
}

func humanVoice(m *telego.Message, topic config.Topic) bool {
	if m == nil || m.Voice == nil || m.MessageID <= 0 || m.SenderChat != nil || m.From == nil || m.From.ID <= 0 || m.From.IsBot {
		return false
	}
	dest, ok := messageTopic(m)
	return ok && dest == topic
}

type content struct {
	command string
	named   bool
	mention bool
	other   bool
	tags    []string
}

// Offsets count UTF-16 code units. Mask quoted and code spans before
// interpreting entities, independently of their order in the update.
func parseContent(text string, entities []telego.MessageEntity, bot telego.User, names []*regexp.Regexp) content {
	units := utf16.Encode([]rune(text))
	blocked := make([]bool, len(units))
	for _, e := range entities {
		if e.Offset < 0 || e.Length <= 0 || e.Offset > len(units)-e.Length {
			return content{}
		}
		switch e.Type {
		case telego.EntityTypeCode, telego.EntityTypePre, telego.EntityTypeBlockquote, telego.EntityTypeExpandableBlockquote:
			for i := e.Offset; i < e.Offset+e.Length; i++ {
				blocked[i] = true
			}
		}
	}
	var c content
	for _, e := range entities {
		end := e.Offset + e.Length
		if slices.Contains(blocked[e.Offset:end], true) {
			continue
		}
		value := string(utf16.Decode(units[e.Offset:end]))
		switch e.Type {
		case telego.EntityTypeMention, telego.EntityTypeTextMention:
			if e.Type == telego.EntityTypeMention && bot.Username != "" && strings.EqualFold(value, "@"+bot.Username) || e.Type == telego.EntityTypeTextMention && e.User != nil && e.User.ID == bot.ID {
				c.mention = true
			} else if strings.TrimSpace(string(utf16.Decode(units[:e.Offset]))) == "" {
				c.other = true
				// A display name may match a configured alias but the entity
				// unambiguously addresses another Telegram account.
				for i := e.Offset; i < end; i++ {
					blocked[i] = true
				}
			}
		case telego.EntityTypeBotCommand:
			if e.Offset == 0 {
				c.command = value
			}
		case telego.EntityTypeHashtag:
			c.tags = append(c.tags, strings.TrimPrefix(value, "#"))
		}
	}
	if len(names) > 0 {
		line, _, _ := strings.Cut(text, "\n")
		opening := strings.TrimLeftFunc(line, unicode.IsSpace)
		for _, name := range names {
			if match := name.FindStringSubmatchIndex(opening); match != nil && match[3] > 0 {
				start := len(line) - len(opening)
				first := len(utf16.Encode([]rune(line[:start])))
				last := first + len(utf16.Encode([]rune(opening[:match[3]])))
				if !slices.Contains(blocked[first:last], true) {
					c.named = true
					break
				}
			}
		}
	}
	return c
}

func messageTopic(m *telego.Message) (config.Topic, bool) {
	topic := config.Topic{ChatID: m.Chat.ID}
	if m.IsTopicMessage {
		if m.MessageThreadID <= 0 {
			return config.Topic{}, false
		}
		topic.TopicID = int64(m.MessageThreadID)
	} else if m.Chat.Type == telego.ChatTypeSupergroup && m.Chat.IsForum {
		// Telegram omits is_topic_message for General.
		topic.TopicID = 1
	}
	return topic, true
}
