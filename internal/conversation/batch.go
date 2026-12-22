package conversation

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

// Batch refers to whole positions. Through includes every part of the last
// requested album, even when its caption arrived after another request.
type Batch struct {
	First, Through int64
	Anchor         int64
	Tags           []string
	ReadyAt        time.Time
}

// NextBatch expects unprocessed incoming messages in (seq, part) order.
// A zero window always selects one position, even for equal Telegram dates.
func NextBatch(rows []db.Message, window time.Duration) Batch {
	var b Batch
	var end time.Time
	for _, m := range rows {
		if !m.IsTrigger {
			continue
		}
		if b.First == 0 {
			b.First, b.Tags, b.Anchor = m.Seq, m.Tags, m.TelegramMessageID
			if window > 0 {
				end = m.SentAt.Add(window)
				b.ReadyAt = end
			}
		} else if m.Seq != b.Through && (window == 0 || m.SentAt.After(end)) {
			break
		}
		b.Through = m.Seq
	}
	for _, m := range rows {
		if m.Seq > b.Through {
			break
		}
		if m.ReadyAt != nil && m.ReadyAt.After(b.ReadyAt) {
			b.ReadyAt = *m.ReadyAt
		}
	}
	return b
}

var ErrOversize = errors.New("request exceeds context budget")

// Window selects a chronological suffix of rows through the requested
// position. It never cuts an album or drops the first requested position.
// Pass an empty batch to bound idle history. Match Mattermost's estimate
// of three bytes per token, and check the actual serialized request later.
func Window(rows []db.Message, b Batch, tokens int) ([]db.Message, error) {
	for b.First > 0 && len(rows) > 0 && rows[len(rows)-1].Seq > b.Through {
		rows = rows[:len(rows)-1]
	}
	budget := int64(min(tokens, 1<<30)) * 3
	start := len(rows)
	for start > 0 {
		i := start - 1
		for i > 0 && rows[i-1].Seq == rows[i].Seq {
			i--
		}
		if rows[i].Part != 1 || len(rows)-i > 256 {
			break
		}
		for _, m := range rows[i:start] {
			budget -= cost(m)
		}
		if budget < 0 {
			break
		}
		start = i
	}
	selected := rows[start:]
	if b.First > 0 && (len(selected) == 0 || selected[0].Seq > b.First || selected[len(selected)-1].Seq != b.Through) {
		return nil, ErrOversize
	}
	return selected, nil
}

func cost(m db.Message) int64 {
	if m.Excluded {
		return 0
	}
	return int64(32 + len(m.AuthorName) + len(m.Body) + len(m.ForwardOrigin) + len(m.ReplyContext) + len(m.Attachments))
}

// Render labels historical turns as data and preserves sender attribution.
// Only authorized triggers in the new batch are requests. One JSON array
// keeps a clarification, its discussion and all file references together.
func Render(rows []db.Message, b Batch, clarify bool, files map[int64]string) ([]string, error) {
	type turn struct {
		Role    string         `json:"role"`
		ID      int64          `json:"id"`
		Author  string         `json:"author"`
		Sender  *int64         `json:"sender_id,omitempty"`
		ReplyTo *int64         `json:"reply_to,omitempty"`
		Quote   jsontext.Value `json:"reply_context,omitempty"`
		Origin  jsontext.Value `json:"forwarded_from,omitempty"`
		Text    string         `json:"text"`
		Album   *string        `json:"album,omitempty"`
		File    string         `json:"file,omitempty"`
	}
	turns := make([]turn, 0, len(rows))
	for _, m := range rows {
		role := "discussion"
		switch {
		case m.Outgoing:
			role = "previous_agent_answer"
		case m.IsTrigger && m.Seq >= b.First && m.Seq <= b.Through:
			role = "request"
		case m.IsTrigger:
			role = "previous_request"
		}
		turns = append(turns, turn{role, m.TelegramMessageID, m.AuthorName, m.AuthorID, m.ReplyTo, m.ReplyContext, m.ForwardOrigin, m.Body, m.MediaGroupID, files[m.TelegramMessageID]})
	}
	if clarify {
		value, err := json.Marshal(turns)
		if err != nil {
			return nil, err
		}
		return []string{string(value)}, nil
	}
	out := make([]string, 0, len(turns))
	for _, t := range turns {
		value, err := json.Marshal(t)
		if err != nil {
			return nil, err
		}
		out = append(out, string(value))
	}
	return out, nil
}
