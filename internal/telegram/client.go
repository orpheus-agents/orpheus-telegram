package telegram

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

type Client struct {
	bot  *telego.Bot
	http *http.Client
}

func NewClient(token, proxy string) (*Client, error) {
	return newClient(token, proxy, "https://api.telegram.org")
}

const requestTimeout = 45 * time.Second

func newClient(token, proxy, server string) (*Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("invalid TELEGRAM_PROXY_URL")
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
			transport.Proxy = http.ProxyURL(u)
		default:
			return nil, errors.New("invalid TELEGRAM_PROXY_URL scheme")
		}
	}
	httpClient := &http.Client{Timeout: requestTimeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	bot, err := telego.NewBot(token, telego.WithAPICaller(checkedCaller{ta.HTTPCaller{Client: httpClient}}), telego.WithAPIServer(server), telego.WithDiscardLogger())
	if errors.Is(err, telego.ErrInvalidToken) || errors.Is(err, telego.ErrEmptyToken) {
		return nil, errors.New("invalid Telegram bot token format")
	}
	if err != nil {
		return nil, errors.New("invalid Telegram bot configuration")
	}
	return &Client{bot: bot, http: httpClient}, nil
}

// APIError retains only fields needed to decide whether to retry a request.
// Raw errors can include a URL containing the bot token.
type APIError struct {
	Code          int
	RetryAfter    time.Duration
	InvalidMarkup bool
}

func (e *APIError) Error() string { return fmt.Sprintf("Telegram API error %d", e.Code) }

func safeError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if api, ok := errors.AsType[*ta.Error](err); ok && api != nil {
		e := &APIError{Code: api.ErrorCode}
		if api.Parameters != nil && api.Parameters.RetryAfter > 0 {
			e.RetryAfter = time.Duration(api.Parameters.RetryAfter) * time.Second
		}
		description := strings.ToLower(api.Description)
		if api.ErrorCode == http.StatusBadRequest {
			for _, reason := range []string{"can't parse entities", "can't parse markdown", "can't parse rich message", "invalid markdown"} {
				if strings.Contains(description, reason) {
					e.InvalidMarkup = true
					break
				}
			}
		}
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errors.New("request to Telegram failed")
}

func (c *Client) Me(ctx context.Context) (telego.User, error) {
	me, err := c.bot.GetMe(ctx)
	if err != nil {
		return telego.User{}, safeError(ctx, err)
	}
	if me == nil || me.ID <= 0 || !me.IsBot || me.Username == "" {
		return telego.User{}, errors.New("invalid Telegram bot identity")
	}
	return telego.User{ID: me.ID, IsBot: true, Username: me.Username, FirstName: me.FirstName}, nil
}

type Cursor struct {
	Offset     int64
	PollAt     time.Time
	LastUpdate time.Time
}

// Poll reads one page. Only the caller can advance the offset by committing
// the returned cursor in the same transaction as the updates.
func (c *Client) Poll(ctx context.Context, committed Cursor) ([]telego.Update, Cursor, error) {
	params := &telego.GetUpdatesParams{Timeout: 30, AllowedUpdates: []string{"message", "edited_message", "my_chat_member"}}
	started := time.Now()
	params.Offset = int(committed.OffsetAt(started))
	updates, err := c.bot.GetUpdates(ctx, params)
	if err != nil {
		return nil, committed, safeError(ctx, err)
	}
	if len(updates) == 0 {
		return nil, committed, nil
	}
	return updates, Cursor{PollAt: started, Offset: int64(updates[len(updates)-1].UpdateID) + 1, LastUpdate: time.Now().UTC()}, nil
}

// General is routed as topic 1, but Telegram expects an ordinary chat send.
func threadID(topic config.Topic) int {
	if topic.ChatID < 0 && topic.TopicID == 1 {
		return 0
	}
	return int(topic.TopicID)
}

func (c *Client) Typing(ctx context.Context, topic config.Topic) error {
	return safeError(ctx, c.bot.SendChatAction(ctx, &telego.SendChatActionParams{
		ChatID: telego.ChatID{ID: topic.ChatID}, MessageThreadID: threadID(topic), Action: "typing",
	}))
}

var ErrWrongDestination = errors.New("unexpected chat or topic in Telegram receipt")

type SendOptions struct {
	QuoteOffset  int // UTF-16 offset of a transcript body after the header.
	Rich, Silent bool
	ReplyTo      *int64
}

// Send makes exactly one attempt. The delivery queue owns retries and
// splitting a rejected rich message into plain text parts.
func (c *Client) Send(ctx context.Context, topic config.Topic, body string, opts SendOptions) (int64, error) {
	chat := telego.ChatID{ID: topic.ChatID}
	var reply *telego.ReplyParameters
	if (topic.ChatID < 0 || opts.QuoteOffset > 0) && opts.ReplyTo != nil {
		reply = &telego.ReplyParameters{MessageID: int(*opts.ReplyTo), AllowSendingWithoutReply: opts.QuoteOffset == 0}
	}
	var m *telego.Message
	var err error
	if opts.Rich {
		m, err = c.bot.SendRichMessage(ctx, &telego.SendRichMessageParams{ChatID: chat, MessageThreadID: threadID(topic), DisableNotification: opts.Silent, ReplyParameters: reply, RichMessage: telego.InputRichMessage{Markdown: body}})
	} else {
		params := &telego.SendMessageParams{ChatID: chat, MessageThreadID: threadID(topic), DisableNotification: opts.Silent, ReplyParameters: reply, Text: body}
		if opts.QuoteOffset > 0 {
			params.LinkPreviewOptions = &telego.LinkPreviewOptions{IsDisabled: true}
			params.Entities = []telego.MessageEntity{{Type: telego.EntityTypeExpandableBlockquote, Offset: opts.QuoteOffset, Length: units(body) - opts.QuoteOffset}}
		}
		m, err = c.bot.SendMessage(ctx, params)
	}
	if err != nil {
		return 0, safeError(ctx, err)
	}
	if m != nil {
		if dest, ok := messageTopic(m); !ok || dest != topic {
			return 0, ErrWrongDestination
		}
	}
	if m == nil || m.MessageID <= 0 {
		return 0, errors.New("missing Telegram message ID")
	}
	return int64(m.MessageID), nil
}

// OffsetAt makes polling and admission use the same sequence boundary.
// Updates can wait a day before receipt and reset numbering after a week.
func (c Cursor) OffsetAt(at time.Time) int64 {
	const maxAge = 6*24*time.Hour - requestTimeout
	if age := at.Sub(c.LastUpdate); c.Offset > 0 && age >= 0 && age < maxAge {
		return c.Offset
	}
	return 0
}

// Telego decodes an absent or null webhook URL as an empty string.
// Require explicit confirmation before allowing a poller to take over.
type checkedCaller struct{ ta.HTTPCaller }

func (c checkedCaller) Call(ctx context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
	r, err := c.HTTPCaller.Call(ctx, url, data)
	if err == nil && r.Ok && strings.HasSuffix(url, "/getWebhookInfo") {
		var info struct {
			URL *string `json:"url"`
		}
		if json.Unmarshal(r.Result, &info) != nil || info.URL == nil {
			return nil, errors.New("missing webhook URL")
		}
	}
	return r, err
}

func (c *Client) React(ctx context.Context, chatID, messageID int64) error {
	return safeError(ctx, c.bot.SetMessageReaction(ctx, &telego.SetMessageReactionParams{
		ChatID: telego.ChatID{ID: chatID}, MessageID: int(messageID), Reaction: []telego.ReactionType{&telego.ReactionTypeEmoji{Type: "emoji", Emoji: "👀"}},
	}))
}
