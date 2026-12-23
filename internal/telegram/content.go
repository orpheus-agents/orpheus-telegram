package telegram

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

// Content is the durable part of a supported Telegram message. The router
// independently authorizes the sender in the current chat.
type Content struct {
	Author  string
	Text    string
	ReplyTo *int64
	Origin  *Origin
	File    *File
}

type Origin struct {
	Kind      string
	ID        int64  `yaml:"id,omitempty"`
	Name      string `yaml:"name,omitempty"`
	Date      int64
	MessageID int64 `json:",omitzero" yaml:"message_id,omitempty"`
}

type File struct {
	ID   string `json:"file_id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int64  `json:"size"`
	Kind string `json:"kind"`
}

func Extract(m *telego.Message, limits config.Files) Content {
	c := Content{Text: cmp.Or(m.Text, m.Caption)}
	if m.SenderChat != nil {
		c.Author = m.SenderChat.Title
	} else if m.From != nil {
		c.Author = displayName(*m.From)
	}
	if reply := m.ReplyToMessage; reply != nil && reply.MessageID > 0 && reply.ForumTopicCreated == nil {
		c.ReplyTo = new(int64(reply.MessageID))
	} else if ext := m.ExternalReply; ext != nil && ext.Chat != nil && ext.Chat.ID == m.Chat.ID && ext.MessageID > 0 {
		c.ReplyTo = new(int64(ext.MessageID))
	}
	switch f := m.ForwardOrigin.(type) {
	case *telego.MessageOriginUser:
		c.Origin = &Origin{"user", f.SenderUser.ID, displayName(f.SenderUser), f.Date, 0}
	case *telego.MessageOriginHiddenUser:
		c.Origin = &Origin{Kind: "hidden_user", Name: f.SenderUserName, Date: f.Date}
	case *telego.MessageOriginChat:
		c.Origin = &Origin{"chat", f.SenderChat.ID, f.SenderChat.Title, f.Date, 0}
	case *telego.MessageOriginChannel:
		c.Origin = &Origin{"channel", f.Chat.ID, f.Chat.Title, f.Date, int64(f.MessageID)}
	}
	switch {
	case m.Voice != nil || m.VideoNote != nil || m.Animation != nil || m.Sticker != nil:
	case len(m.Photo) > 0:
		p := photo(m.Photo, min(limits.MaxImageBytes, limits.MaxBatchBytes, 20<<20))
		c.File = &File{p.FileID, "photo.jpg", "image/jpeg", int64(p.FileSize), "photo"}
	case m.Document != nil:
		d := m.Document
		c.File = &File{d.FileID, cmp.Or(d.FileName, "document"), d.MimeType, d.FileSize, "document"}
	case m.Video != nil:
		v := m.Video
		c.File = &File{v.FileID, cmp.Or(v.FileName, "video.mp4"), v.MimeType, v.FileSize, "video"}
	case m.Audio != nil:
		a := m.Audio
		c.File = &File{a.FileID, cmp.Or(a.FileName, "audio"), a.MimeType, a.FileSize, "audio"}
	}
	return c
}

func displayName(user telego.User) string {
	return cmp.Or(strings.TrimSpace(user.FirstName+" "+user.LastName), user.Username, fmt.Sprint(user.ID))
}

// Prefer the most pixels within the known limit. Keep one oversized
// reference if none fit so the agent can see why the photo was skipped.
func photo(sizes []telego.PhotoSize, limit int64) telego.PhotoSize {
	best := sizes[0]
	for _, p := range sizes[1:] {
		if int64(p.FileSize) > limit {
			continue
		}
		if int64(best.FileSize) > limit || best.FileSize == 0 && p.FileSize > 0 ||
			(p.FileSize == 0) == (best.FileSize == 0) && int64(p.Width)*int64(p.Height) > int64(best.Width)*int64(best.Height) {
			best = p
		}
	}
	return best
}

func (f File) Limit(limits config.Files) int64 {
	if f.Kind == "photo" || f.Kind == "document" && strings.HasPrefix(strings.ToLower(f.MIME), "image/") {
		return limits.MaxImageBytes
	}
	return limits.MaxFileBytes
}

// Quote contains data from one visible reply, never a second request or a download.
type Quote struct {
	Sender int64  `json:"sender,omitzero" yaml:"sender_id,omitempty"`
	BotID  int64  `json:"bot_id,omitzero" yaml:"bot_id,omitempty"`
	Author string `json:"author"`
	Text   string `json:"text,omitempty" yaml:"text,omitempty"`
	Media  string `json:"media,omitempty" yaml:"media,omitempty"`
	Name   string `json:"name,omitempty" yaml:"name,omitempty"`
}

func (r *Router) quote(m *telego.Message, topic config.Topic) *Quote {
	if m == nil || m.MessageID <= 0 || m.ForumTopicCreated != nil {
		return nil
	}
	if dest, ok := messageTopic(m); !ok || dest != topic {
		return nil
	}
	if m.SenderChat == nil && m.From != nil && m.From.IsBot && m.From.ID != r.bot.ID {
		if flow, _ := r.routes.Resolve(m.Chat.Type, topic, config.Sender{ID: m.From.ID, IsBot: true}); flow == "" {
			return nil
		}
	}
	c := Extract(m, config.Files{})
	clip := func(v string, n int) string {
		chars := []rune(strings.ReplaceAll(v, "\x00", "�"))
		if len(chars) > n {
			return string(chars[:n-1]) + "…"
		}
		return string(chars)
	}
	q := Quote{Author: clip(c.Author, 128), Text: clip(c.Text, 1024)}
	if m.SenderChat == nil && m.From != nil && m.From.IsBot {
		q.BotID = m.From.ID
	}
	if c.File != nil {
		q.Media = c.File.Kind
		q.Name = clip(c.File.Name, 128)
	}
	if q.Text == "" && q.Media == "" {
		return nil
	}
	return &q
}
