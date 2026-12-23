package service

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

type address struct {
	bot   int64
	topic config.Topic
}

type outbound struct {
	busy sync.Map
}

// Take the same address slot as agent deliveries before claiming a reply.
// A migration may invalidate a row between the scan and the claim.
func (w *workers) scheduleReplies(ctx context.Context, q *db.Queries) (map[address]bool, error) {
	scan, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := q.ReplyHeads(scan)
	if err != nil {
		return nil, err
	}
	pending := make(map[address]bool, len(rows))
	for _, row := range rows {
		key := address{row.BotID, config.Topic{ChatID: row.ChatID, TopicID: row.TopicID}}
		b, ok := w.bots[key.bot]
		if !ok {
			continue
		}
		if row.Workflow != "" {
			kind := "supergroup"
			if row.ChatID > 0 {
				kind = "private"
			}
			workflow, allowed := b.executor.Routes.Resolve(kind, key.topic, config.Sender{ID: row.SenderID, IsBot: row.SenderBot})
			if !allowed || workflow != row.Workflow {
				if err := q.DeleteReply(scan, db.DeleteReplyParams{ID: row.ID, Attempts: row.Attempts}); err != nil {
					return nil, err
				}
				continue
			}
		}
		pending[key] = true
		if !row.Due {
			continue
		}
		send, stop := context.WithCancel(ctx)
		if _, busy := w.outbound.busy.LoadOrStore(key, stop); busy {
			stop()
			continue
		}
		w.group.Go(func() {
			defer stop()
			defer w.outbound.busy.Delete(key)
			if err := dispatchReply(send, q, b, key.topic, row); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Telegram command reply failed")
			}
		})
	}
	return pending, nil
}

func dispatchReply(ctx context.Context, q *db.Queries, b bot, topic config.Topic, row db.ReplyHeadsRow) error {
	claim, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if row.Attempts >= delivery.MaxAttempts {
		slog.WarnContext(ctx, "Telegram command reply attempts exhausted")
		return q.DeleteReply(claim, db.DeleteReplyParams{ID: row.ID, Attempts: row.Attempts})
	}
	body, err := q.AttemptReply(claim, db.AttemptReplyParams{ID: row.ID, Attempts: row.Attempts})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, sendErr := b.client.Send(ctx, topic, body, telegram.SendOptions{})
	// Keep the lease for an interrupted send, but record a known API
	// response even when shutdown races the return from Telegram.
	if errors.Is(sendErr, context.Canceled) || errors.Is(sendErr, context.DeadlineExceeded) {
		return sendErr
	}
	record, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	if sendErr != nil {
		delay, permanent := delivery.RetryDelay(row.Attempts+1, sendErr)
		if !permanent && row.Attempts+1 < delivery.MaxAttempts {
			return q.DelayReply(record, db.DelayReplyParams{ID: row.ID, Attempts: row.Attempts + 1, DelaySeconds: int64(delay / time.Second)})
		}
		slog.WarnContext(ctx, "Telegram command reply rejected or exhausted")
	}
	return q.DeleteReply(record, db.DeleteReplyParams{ID: row.ID, Attempts: row.Attempts + 1})
}

func (w *workers) scheduleSends(ctx context.Context, q *db.Queries) error {
	pending, err := w.scheduleReplies(ctx, q)
	if err != nil {
		return err
	}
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
			if pending[key] {
				continue
			}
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
	o.busy.Range(func(k, v any) bool {
		key := k.(address)
		if cancel, ok := v.(context.CancelFunc); ok && key.bot == botID && key.topic.ChatID == chatID {
			cancel()
		}
		return true
	})
}
