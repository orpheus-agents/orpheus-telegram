// Package service runs one poller per bot and serializes work per dialog.
package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/dialog"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

type transport interface {
	delivery.Sender
	Poll(context.Context, telegram.Cursor) ([]telego.Update, telegram.Cursor, error)
	Typing(context.Context, config.Topic) error
}

type bot struct {
	client   transport
	inbox    *dialog.Inbox
	executor *dialog.Executor
}

type workers struct {
	pool                  *pgxpool.Pool
	bots                  map[int64]bot
	orphan                *dialog.Executor
	group                 sync.WaitGroup
	steps, streams, sends sync.Map
	wake                  chan struct{}
}

func (w *workers) executor(id int64) *dialog.Executor {
	if b, ok := w.bots[id]; ok {
		return b.executor
	}
	return w.orphan
}

func (w *workers) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *workers) run(ctx context.Context) error {
	if err := dialog.Recover(ctx, w.pool, w.executor); err != nil {
		return err
	}
	for _, b := range w.bots {
		b.inbox.OnStop = w.interrupt
		w.group.Go(func() { w.poll(ctx, b) })
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	defer w.group.Wait()
	for ctx.Err() == nil {
		if err := w.schedule(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "Failed to read Telegram work queues")
		}
		select {
		case <-ctx.Done():
		case <-w.wake:
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func (w *workers) poll(ctx context.Context, b bot) {
	replies := make(chan dialog.Reply, 128)
	w.group.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case reply := <-replies:
				if _, err := b.client.Send(ctx, reply.Topic, reply.Text, false); err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "Telegram command reply failed")
				}
			}
		}
	})
	for ctx.Err() == nil {
		cursor, err := b.inbox.Cursor(ctx)
		if err == nil {
			page, next, e := b.client.Poll(ctx, cursor)
			err = e
			if err == nil && len(page) > 0 {
				out, e := b.inbox.Accept(ctx, page, next)
				err = e
				if err == nil {
					w.notify()
					for _, r := range out {
						select {
						case <-ctx.Done():
							return
						case replies <- r:
						}
					}
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "Telegram polling or page commit failed")
			delay := time.Second
			if e, ok := errors.AsType[*telegram.APIError](err); ok {
				delay = max(delay, e.RetryAfter)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}
}

func (w *workers) schedule(ctx context.Context) error {
	q := db.New(w.pool)
	ready, err := q.Ready(ctx)
	if err != nil {
		return err
	}
	for _, row := range ready {
		op, stop := context.WithCancel(ctx)
		if _, busy := w.steps.LoadOrStore(row.ID, stop); busy {
			stop()
			continue
		}
		w.group.Go(func() {
			defer w.steps.Delete(row.ID)
			defer stop()
			s, err := w.executor(row.BotID).Step(op, row.ID)
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Telegram dialog step failed", "dialog", row.ID)
			}
			if s.ID == 0 || op.Err() != nil {
				return
			}
			if s.Active() && s.Cancel == nil && s.Submit == nil {
				w.watch(ctx, op, s)
			} else if !s.Active() {
				// A missing session can retire a run without a terminal event.
				if stop, ok := w.streams.Load(s.ID); ok {
					stop.(context.CancelFunc)()
				}
			}
		})
	}
	due, err := q.DueParts(ctx, 64)
	if err != nil {
		return err
	}
	for _, part := range due {
		b, ok := w.bots[part.BotID]
		if !ok {
			continue
		}
		send, stop := context.WithCancel(ctx)
		if _, busy := w.sends.LoadOrStore(part.DialogID, stop); busy {
			stop()
			continue
		}
		w.group.Go(func() {
			defer w.sends.Delete(part.DialogID)
			defer stop()
			if err := delivery.Dispatch(send, w.pool, b.client, part); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Telegram delivery failed", "dialog", part.DialogID)
				return
			}
			if err := b.executor.Compact(ctx, part.DialogID); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Failed to trim dialog history", "dialog", part.DialogID)
			}
		})
	}
	return nil
}

func (w *workers) watch(ctx, op context.Context, s dialog.State) {
	sid := s.Session.ID
	stream, cancel := context.WithCancel(ctx)
	if _, busy := w.streams.LoadOrStore(s.ID, cancel); busy {
		cancel()
		return
	}
	// Register first. An interrupt that raced registration either
	// cancelled the step or can now find and cancel the stream.
	if op.Err() != nil {
		cancel()
		w.streams.Delete(s.ID)
		return
	}
	w.group.Go(func() {
		b := w.bots[s.BotID]
		x := b.executor
		defer cancel()
		w.group.Go(func() { typing(stream, b.client, config.Topic{ChatID: s.ChatID, TopicID: s.TopicID}) })
		after := ""
		if s.EventCursor != nil {
			after = *s.EventCursor
		}
		session, err := uuid.Parse(sid)
		if err != nil {
			w.streams.Delete(s.ID)
			slog.ErrorContext(ctx, "Invalid stored session ID", "dialog", s.ID)
			return
		}
		err = x.Core.Watch(stream, session, after, func(e orpheus.Event) error {
			var active bool
			err := pgx.BeginFunc(stream, w.pool, func(tx pgx.Tx) error {
				q := db.New(tx)
				row, err := q.LockDialogByID(stream, s.ID)
				if err != nil {
					return err
				}
				current, err := dialog.Load(row)
				if err != nil {
					return err
				}
				if current.Generation != s.Generation || current.Session.Latest.ID != s.Session.Latest.ID {
					return dialog.ErrReconnect
				}
				if err := current.Apply(stream, q, x.Policies[s.Workflow], x.Catalog, sid, e); err != nil {
					return err
				}
				active = current.Active()
				return nil
			})
			if err != nil {
				return err
			}
			w.notify()
			if !active {
				if err := x.Compact(ctx, s.ID); err != nil {
					return err
				}
				return dialog.ErrReconnect
			}
			return nil
		})
		cancel()
		if ctx.Err() == nil && !errors.Is(err, dialog.ErrReconnect) {
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
		w.streams.Delete(s.ID)
		// Once the cursor is committed an active dialog can have no
		// deadline. Retry the wake if PostgreSQL was down at disconnect.
		for ctx.Err() == nil {
			if err := db.New(w.pool).WakeDialog(ctx, s.ID); err == nil {
				w.notify()
				return
			}
			slog.WarnContext(ctx, "Failed to schedule Telegram stream recovery", "dialog", s.ID)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	})
}

func typing(ctx context.Context, client transport, topic config.Topic) {
	for ctx.Err() == nil {
		delay := 4 * time.Second
		if e, ok := errors.AsType[*telegram.APIError](client.Typing(ctx, topic)); ok {
			delay = max(delay, e.RetryAfter)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// interrupt runs only after a committed /stop, /new or membership reset.
// Cancel local network calls before reconciling their durable outcome.
func (w *workers) interrupt(id int64, reset bool) {
	for _, work := range []*sync.Map{&w.steps, &w.streams, &w.sends} {
		if work == &w.sends && !reset {
			continue
		}
		if stop, ok := work.Load(id); ok {
			stop.(context.CancelFunc)()
		}
	}
	w.notify()
}
