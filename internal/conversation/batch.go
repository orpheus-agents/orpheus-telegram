package conversation

import (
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
	quotes := map[int64]int{}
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
			budget -= cost(m, quotes)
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

func cost(m db.Message, quotes map[int64]int) int64 {
	if m.Excluded {
		return 0
	}
	// We scan newest to oldest. Render keeps the earliest quote unless
	// we can include the original recording itself.
	extra := len(m.ReplyContext)
	if m.VoiceSeconds > 0 {
		extra -= quotes[m.TelegramMessageID]
	}
	if m.ReplyTo != nil && len(m.ReplyContext) > 0 {
		var q struct {
			Media string `json:"media"`
		}
		if json.Unmarshal(m.ReplyContext, &q) == nil && q.Media == "voice" {
			extra -= quotes[*m.ReplyTo]
			quotes[*m.ReplyTo] = len(m.ReplyContext)
		}
	}
	return int64(32 + len(m.AuthorName) + len(m.Body) + len(m.ForwardOrigin) + extra + len(m.Attachments))
}
