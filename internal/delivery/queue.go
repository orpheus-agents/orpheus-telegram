// Package delivery persists Telegram sends independently from agent runs.
package delivery

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

const MaxAttempts = 3

type Source struct {
	Kind      string
	ID, RunID uuid.UUID
}

// Stage runs in the transaction consuming the source event. Only the
// first part is initially eligible. Split long text on Unicode boundaries
// and send it as plain text to avoid breaking Markdown across messages.
func Stage(ctx context.Context, q *db.Queries, d db.Dialog, source Source, body string, final bool, anchor int64) error {
	if source.ID == uuid.Nil || strings.TrimSpace(body) == "" {
		return errors.New("missing delivery source or body")
	}
	text := []rune(body)
	p := db.StagePartParams{BotID: d.BotID, DialogID: d.ID, Generation: d.Generation, Kind: source.Kind, SourceID: pgtype.UUID{Bytes: source.ID, Valid: true}, RunID: pgtype.UUID{Bytes: source.RunID, Valid: source.RunID != uuid.Nil}, Part: 1, Rich: final && len(text) <= 4096, IsFinal: final, RetryAt: new(time.Now())}
	if final && d.ChatID < 0 && anchor > 0 {
		p.ReplyTo = &anchor
	}
	for len(text) > 0 {
		n := min(len(text), 4096)
		p.Body = string(text[:n])
		text = text[n:]
		if strings.TrimSpace(p.Body) == "" {
			continue
		}
		count, err := q.StagePart(ctx, p)
		if err != nil || count == 0 {
			return err
		}
		p.Part++
		p.ReplyTo = nil
		p.RetryAt = nil
	}
	return nil
}

type Sender interface {
	Send(context.Context, config.Topic, string, telegram.SendOptions) (int64, error)
}

// Dispatch verifies a due candidate under the dialog lock, records the
// attempt, then sends outside the transaction. The lease exceeds the
// Telegram HTTP timeout. A crash can duplicate only an unconfirmed part.
func Dispatch(ctx context.Context, pool *pgxpool.Pool, client Sender, candidate db.Delivery, metrics *telemetry.Metrics) error {
	var retired bool
	var attempt db.Delivery
	var workflow string
	var topic config.Topic
	err := locked(ctx, pool, candidate, func(q *db.Queries, d db.Dialog, p db.Delivery) error {
		if p.RetryAt == nil || p.RetryAt.After(time.Now()) || p.Attempts != candidate.Attempts {
			return nil
		}
		if p.Attempts >= MaxAttempts {
			retired = true
			return finish(ctx, q, p, nil, nil, true)
		}
		topic = config.Topic{ChatID: d.ChatID, TopicID: d.TopicID}
		workflow = d.Workflow
		attempt = p
		attempt.Attempts++
		return q.AttemptPart(ctx, db.AttemptPartParams{BotID: p.BotID, Kind: p.Kind, SourceID: p.SourceID, Part: p.Part, RetryAt: new(time.Now().Add(time.Minute))})
	})
	if err == nil && retired && metrics != nil {
		metrics.Undeliverable.Inc()
	}
	if err != nil || attempt.Part == 0 {
		return err
	}
	if metrics != nil && attempt.Attempts > 1 {
		metrics.Retries.Inc()
	}
	id, sendErr := client.Send(ctx, topic, attempt.Body, telegram.SendOptions{Rich: attempt.Rich, ReplyTo: attempt.ReplyTo, Silent: attempt.Kind == "message" && !attempt.IsFinal})
	log := slog.With("bot_id", attempt.BotID, "chat_id", telemetry.Chat(topic.ChatID), "topic_id", topic.TopicID, "workflow", workflow, "dialog_id", attempt.DialogID, "source_id", uuid.UUID(attempt.SourceID.Bytes), "part", attempt.Part, "attempt", attempt.Attempts)
	if attempt.RunID.Valid {
		log = log.With("run_id", uuid.UUID(attempt.RunID.Bytes))
	}
	if sendErr == nil {
		log.InfoContext(ctx, "Telegram send", "result", "sent", "message_id", id)
	} else {
		if metrics != nil {
			metrics.Errors.Inc()
		}
		reason := "transport"
		code := 0
		if e, ok := errors.AsType[*telegram.APIError](sendErr); ok {
			reason = "api"
			code = e.Code
		} else if errors.Is(sendErr, telegram.ErrWrongDestination) {
			reason = "wrong_destination"
		}
		log.WarnContext(ctx, "Telegram send", "result", "failed", "reason", reason, "code", code)
	}
	// Commit the result even when shutdown races a successful send.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = locked(ctx, pool, attempt, func(q *db.Queries, d db.Dialog, p db.Delivery) error {
		if p.Attempts != attempt.Attempts || p.RetryAt == nil {
			return nil
		}
		if sendErr != nil {
			delay, permanent := retry(&p, sendErr)
			if permanent || p.Attempts >= MaxAttempts {
				retired = true
				return finish(ctx, q, p, nil, nil, true)
			}
			return finish(ctx, q, p, nil, new(time.Now().Add(delay)), false)
		}
		if err := finish(ctx, q, p, &id, nil, false); err != nil {
			return err
		}
		if p.IsFinal {
			count, err := q.InsertMessage(ctx, db.InsertMessageParams{DialogID: d.ID, Seq: d.LastSeq + 1, Part: 1, TelegramMessageID: id, SentAt: time.Now(), AuthorID: &p.BotID, AuthorName: "agent", IsBot: true, Outgoing: true, Body: p.Body, Tags: []string{}})
			if err != nil {
				return err
			}
			if count != 1 {
				return errors.New("duplicate Telegram response ID")
			}
			if err := q.AdvanceOutput(ctx, d.ID); err != nil {
				return err
			}
		}
		return q.ActivatePart(ctx, db.ActivatePartParams{BotID: p.BotID, Kind: p.Kind, SourceID: p.SourceID, Part: p.Part + 1})
	})
	if err == nil && retired && metrics != nil {
		metrics.Undeliverable.Inc()
	}
	return err
}

func locked(ctx context.Context, pool *pgxpool.Pool, c db.Delivery, fn func(*db.Queries, db.Dialog, db.Delivery) error) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		d, err := q.LockDialogByID(ctx, c.DialogID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Generation != c.Generation || d.BotID != c.BotID {
			return nil
		}
		p, err := q.LockPart(ctx, db.LockPartParams{BotID: c.BotID, Kind: c.Kind, SourceID: c.SourceID, Part: c.Part})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.DialogID != d.ID || p.Generation != d.Generation {
			return nil
		}
		return fn(q, d, p)
	})
}

func finish(ctx context.Context, q *db.Queries, p db.Delivery, id *int64, at *time.Time, failed bool) error {
	return q.FinishPart(ctx, db.FinishPartParams{BotID: p.BotID, Kind: p.Kind, SourceID: p.SourceID, Part: p.Part, Rich: p.Rich, TelegramMessageID: id, Failed: failed, RetryAt: at})
}

func retry(p *db.Delivery, err error) (time.Duration, bool) {
	if e, ok := errors.AsType[*telegram.APIError](err); ok && p.Rich && e.InvalidMarkup {
		p.Rich = false
		return 0, false
	}
	return RetryDelay(p.Attempts, err)
}

// RetryDelay classifies a failed send after any rich-text fallback.
// The second result marks permanent failures, including a wrong destination.
func RetryDelay(attempts int, err error) (time.Duration, bool) {
	if errors.Is(err, telegram.ErrWrongDestination) {
		return 0, true
	}
	delay := time.Second << min(5, attempts-1)
	if e, ok := errors.AsType[*telegram.APIError](err); ok {
		switch {
		case e.Code == http.StatusTooManyRequests:
			return max(delay, e.RetryAfter), false
		case e.Code >= 400 && e.Code < 500 && e.Code != http.StatusRequestTimeout:
			return 0, true
		}
	}
	return delay, false
}
