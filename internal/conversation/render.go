package conversation

import (
	"encoding/json/v2"
	"fmt"
	"strings"

	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"go.yaml.in/yaml/v3"
)

type header struct {
	Source  string           `yaml:"source,omitempty"`
	Seconds int              `yaml:"duration_seconds,omitempty"`
	Role    string           `yaml:"role"`
	ID      int64            `yaml:"id"`
	Author  string           `yaml:"author"`
	Sender  *int64           `yaml:"sender_id,omitempty"`
	ReplyTo *int64           `yaml:"reply_to,omitempty"`
	Quote   *telegram.Quote  `yaml:"reply_context,omitempty"`
	Origin  *telegram.Origin `yaml:"forwarded_from,omitempty"`
	Album   *string          `yaml:"album,omitempty"`
	File    string           `yaml:"file,omitempty"`
}

// Render keeps one document per Telegram message at the start of a run.
// During a run Orpheus delivers each input independently, so a clarification
// and its context need one document and one delivery receipt.
func Render(rows []db.Message, b Batch, clarify bool, files map[int64]string) ([]string, error) {
	voices := map[int64]bool{}
	for _, m := range rows {
		if m.VoiceSeconds > 0 {
			voices[m.TelegramMessageID] = true
		}
	}
	headers := make([]header, len(rows))
	for i, m := range rows {
		h := &headers[i]
		h.ID, h.Author, h.Sender = m.TelegramMessageID, m.AuthorName, m.AuthorID
		h.ReplyTo, h.Album, h.File = m.ReplyTo, m.MediaGroupID, files[m.TelegramMessageID]
		if m.VoiceSeconds > 0 {
			h.Source, h.Seconds = "voice", m.VoiceSeconds
		}
		switch {
		case m.Outgoing:
			h.Role = "previous_agent_answer"
		case m.IsTrigger && m.Seq >= b.First && m.Seq <= b.Through:
			h.Role = "request"
		case m.IsTrigger:
			h.Role = "previous_request"
		default:
			h.Role = "discussion"
		}
		if len(m.ReplyContext) != 0 {
			if err := json.Unmarshal(m.ReplyContext, &h.Quote); err != nil {
				return nil, err
			}
		}
		if h.Quote != nil && h.Quote.Media == "voice" && h.ReplyTo != nil {
			if voices[*h.ReplyTo] {
				h.Quote = nil
			}
			voices[*h.ReplyTo] = true
		}
		if len(m.ForwardOrigin) != 0 {
			if err := json.Unmarshal(m.ForwardOrigin, &h.Origin); err != nil {
				return nil, err
			}
		}
	}
	if clarify && len(rows) > 1 {
		var body strings.Builder
		for i, m := range rows {
			if i > 0 {
				body.WriteString("\n\n")
			}
			fmt.Fprintf(&body, "### %d. %s\n\n> ", i+1, headers[i].Role)
			body.WriteString(quoteLines.Replace(m.Body))
		}
		doc, err := document(map[string][]header{"messages": headers}, body.String())
		if err != nil {
			return nil, err
		}
		return []string{doc}, nil
	}
	out := make([]string, len(rows))
	for i, m := range rows {
		doc, err := document(headers[i], m.Body)
		if err != nil {
			return nil, err
		}
		out[i] = doc
	}
	return out, nil
}

// Prefix every Markdown line, including blank lines, so text cannot
// introduce another top-level section in a combined clarification.
var quoteLines = strings.NewReplacer("\r\n", "\r\n> ", "\r", "\r> ", "\n", "\n> ")

func document(metadata any, text string) (string, error) {
	data, err := yaml.Marshal(metadata)
	if err != nil {
		return "", err
	}
	return "---\n" + string(data) + "---\n" + text, nil
}
