package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/dialog"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

type address struct {
	bot   int64
	topic config.Topic
}

type outbound struct {
	mu      sync.Mutex
	replies map[address][]string
	busy    sync.Map
}

// Replies include public /id calls with no stored dialog. Bound both
// the number of addresses and the number of replies per address.
func (o *outbound) enqueue(ctx context.Context, id int64, replies []dialog.Reply) {
	if len(replies) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.replies == nil {
		o.replies = make(map[address][]string)
	}
	dropped := 0
	for _, r := range replies {
		key := address{id, r.Topic}
		queue := o.replies[key]
		if len(queue) >= 128 || len(queue) == 0 && len(o.replies) >= 128 {
			dropped++
			continue
		}
		o.replies[key] = append(queue, r.Text)
	}
	if dropped > 0 {
		slog.WarnContext(ctx, "Telegram command reply queue full", "dropped", dropped)
	}
}

func (w *workers) scheduleReplies(ctx context.Context) {
	o := &w.outbound
	o.mu.Lock()
	defer o.mu.Unlock()
	for key, queue := range o.replies {
		send, cancel := context.WithCancel(ctx)
		if _, busy := o.busy.LoadOrStore(key, cancel); busy {
			cancel()
			continue
		}
		body := queue[0]
		if len(queue) == 1 {
			delete(o.replies, key)
		} else {
			o.replies[key] = queue[1:]
		}
		w.group.Go(func() {
			ctx := send
			defer cancel()
			defer o.busy.Delete(key)
			for attempt := 1; attempt <= 3; attempt++ {
				_, err := w.bots[key.bot].client.Send(ctx, key.topic, body, telegram.SendOptions{})
				if err == nil || ctx.Err() != nil {
					return
				}
				e, ok := errors.AsType[*telegram.APIError](err)
				if !ok || e.Code != http.StatusTooManyRequests || attempt == 3 {
					slog.WarnContext(ctx, "Telegram command reply failed")
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(max(e.RetryAfter, time.Second)):
				}
			}
		})
	}
}

func (w *workers) scheduleSends(ctx context.Context, q *db.Queries) error {
	w.scheduleReplies(ctx)
	var metrics *telemetry.Metrics
	if w.system != nil {
		metrics = w.system.metrics
	}
	// Scan past a burst in one dialog without sorting the entire outbox.
	skipped := make([]int64, 0, 64)
	for scheduled := 0; scheduled < 64; {
		rows, err := q.DueSends(ctx, skipped)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if scheduled >= 64 {
				break
			}
			part := row.Delivery
			if slices.Contains(skipped, part.DialogID) {
				continue
			}
			skipped = append(skipped, part.DialogID)
			key := address{part.BotID, config.Topic{ChatID: row.ChatID, TopicID: row.TopicID}}
			b, ok := w.bots[part.BotID]
			if !ok {
				continue
			}
			if _, busy := w.outbound.busy.LoadOrStore(key, true); busy {
				continue
			}
			scheduled++
			send, stop := context.WithCancel(ctx)
			w.sends.Store(part.DialogID, stop)
			w.group.Go(func() {
				defer w.outbound.busy.Delete(key)
				defer w.sends.Delete(part.DialogID)
				defer stop()
				if err := delivery.Dispatch(send, w.pool, b.client, part, metrics); err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "Telegram delivery failed", "dialog_id", part.DialogID)
					return
				}
				if err := b.executor.Compact(ctx, part.DialogID); err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "Failed to trim dialog history", "dialog_id", part.DialogID)
				}
			})
		}
		if len(rows) < 64 {
			break
		}
	}
	return nil
}

// A migrated group may also have /id replies without a dialog row.
func (o *outbound) drop(botID, chatID int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for key := range o.replies {
		if key.bot == botID && key.topic.ChatID == chatID {
			delete(o.replies, key)
		}
	}
	o.busy.Range(func(k, v any) bool {
		key := k.(address)
		if cancel, ok := v.(context.CancelFunc); ok && key.bot == botID && key.topic.ChatID == chatID {
			cancel()
		}
		return true
	})
}
