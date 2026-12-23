// Package service runs one poller per bot and serializes work per dialog.
package service

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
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
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

type transport interface {
	delivery.Sender
	Poll(context.Context, telegram.Cursor) ([]telego.Update, telegram.Cursor, error)
	Typing(context.Context, config.Topic) error
	React(context.Context, int64, int64) error
}

type bot struct {
	client   transport
	inbox    *dialog.Inbox
	executor *dialog.Executor
}

type workers struct {
	system                *system
	pool                  *pgxpool.Pool
	bots                  map[int64]bot
	orphan                *dialog.Executor
	group                 sync.WaitGroup
	steps, streams, sends sync.Map
	displays              sync.Map // One cancel function per admitted batch.
	outbound              outbound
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

func (w *workers) run(ctx, drain context.Context) error {
	cleanup, cancelCleanup := context.WithTimeout(ctx, 10*time.Second)
	err := db.New(w.pool).DiscardOrphanReplies(cleanup, slices.Collect(maps.Keys(w.bots)))
	cancelCleanup()
	if err != nil {
		return err
	}
	if err := dialog.Recover(ctx, w.pool, w.executor); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if w.system != nil {
		w.observe(ctx)
	}
	for id, b := range w.bots {
		b.inbox.OnStop = w.interrupt
		b.inbox.OnMigration = w.outbound.drop
		w.group.Go(func() {
			if err := w.poll(ctx, id, b); err != nil {
				cancel(err)
				if w.system != nil && w.system.stop != nil {
					w.system.stop(err)
				}
			}
		})
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	defer w.group.Wait()
	if w.system != nil {
		defer w.system.running.Store(nil)
	}
	for ctx.Err() == nil {
		if err := w.schedule(ctx, drain); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "Failed to read Telegram work queues")
		}
		select {
		case <-ctx.Done():
		case <-w.wake:
		case <-ticker.C:
		}
	}
	return context.Cause(ctx)
}

func (w *workers) poll(ctx context.Context, id int64, b bot) error {
	firstPoll := true
	for ctx.Err() == nil {
		initial := firstPoll
		cursor, err := b.inbox.Cursor(ctx)
		if err == nil {
			page, next, e := b.client.Poll(ctx, cursor)
			err = e
			firstPoll = false
			if err == nil && len(page) > 0 {
				err = b.inbox.Accept(ctx, page, next)
				if err == nil {
					w.notify()
				}
			}
			if err == nil && w.system != nil {
				w.system.metrics.Poll.WithLabelValues(w.system.slots[id]).SetToCurrentTime()
			}
		}
		if err != nil && ctx.Err() == nil {
			delay := time.Second
			if e, ok := errors.AsType[*telegram.APIError](err); ok {
				// A canceled long poll can briefly outlive its owner at Telegram.
				if e.Code == 401 || e.Code == 403 || (e.Code == 409 && !initial) {
					slog.ErrorContext(ctx, "Telegram polling stopped, check token, webhook and competing pollers", "bot_id", id, "code", e.Code)
					return e
				}
				delay = max(delay, e.RetryAfter)
			}
			slog.WarnContext(ctx, "Telegram polling or page commit failed", "bot_id", id)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
			}
		}
	}
	return nil
}

func (w *workers) schedule(ctx, drain context.Context) error {
	q := db.New(w.pool)
	ready, err := q.Ready(ctx)
	if err != nil {
		return err
	}
	for _, row := range ready {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		op, cancel := context.WithCancel(ctx)
		finish, abort := context.WithCancel(drain)
		stop := context.CancelFunc(func() { abort(); cancel() })
		_, busy := w.steps.LoadOrStore(row.ID, stop)
		// Restore a disconnected stream even if a recording still owns the
		// input step. The event handler checks generation and run under lock.
		if len(row.WatchState) > 0 {
			if _, watching := w.streams.Load(row.ID); !watching {
				s, e := dialog.Load(db.Dialog{ID: row.ID, BotID: row.BotID, ChatID: row.ChatID, TopicID: row.TopicID, Workflow: row.Workflow, Generation: row.Generation, SessionState: row.WatchState, EventCursor: row.EventCursor})
				if _, ok := w.bots[row.BotID]; ok && e == nil && s.Active() {
					w.watch(ctx, op, s)
				}
			}
		}
		if busy {
			stop()
			continue
		}
		w.group.Go(func() {
			defer w.steps.Delete(row.ID)
			defer stop()
			s, err := w.executor(row.BotID).StepWithDrain(op, finish, row.ID)
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Telegram dialog step failed", "dialog_id", row.ID)
			}
			if s.ID == 0 || op.Err() != nil {
				return
			}
			if b, ok := w.bots[s.BotID]; ok && err == nil && len(s.Display) > 0 {
				w.group.Go(func() { w.display(ctx, b, s) })
			}
			if err == nil && s.StartedRun {
				slog.InfoContext(ctx, "Orpheus run accepted", "bot_id", s.BotID, "dialog_id", s.ID, "chat_id", telemetry.Chat(s.ChatID), "topic_id", s.TopicID, "workflow", s.Workflow, "message_id", s.Session.Anchor, "run_id", s.Session.Latest.ID)
			}
			if b, ok := w.bots[s.BotID]; ok && err == nil && s.StartedRun && s.Session.Anchor > 0 && b.executor.Policies[s.Workflow].Workflow.RequestReactions {
				w.group.Go(func() {
					short, cancel := context.WithTimeout(ctx, 3*time.Second)
					defer cancel()
					if err := b.client.React(short, s.ChatID, s.Session.Anchor); err != nil {
						slog.DebugContext(ctx, "Telegram reaction failed", "dialog_id", s.ID)
					}
				})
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
	return w.scheduleSends(ctx, q)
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
			slog.ErrorContext(ctx, "Invalid stored session ID", "dialog_id", s.ID)
			return
		}
		err = x.Core.Watch(stream, session, after, func(e orpheus.Event) error {
			var active bool
			var status string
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
				status = current.Session.Latest.Status
				return nil
			})
			if err != nil {
				return err
			}
			w.notify()
			if !active {
				slog.InfoContext(ctx, "Orpheus run finished", "bot_id", s.BotID, "dialog_id", s.ID, "workflow", s.Workflow, "run_id", s.Session.Latest.ID, "result", status)
				if err := x.Compact(ctx, s.ID); err != nil {
					return err
				}
				return dialog.ErrReconnect
			}
			return nil
		})
		if e, ok := errors.AsType[*orpheus.Error](err); ok && e.Status == 404 && e.Code == "session_not_found" {
			if err = x.SessionMissing(stream, s); err == nil {
				err = dialog.ErrReconnect
			}
		}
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
			slog.WarnContext(ctx, "Failed to schedule Telegram stream recovery", "dialog_id", s.ID)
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
	if reset {
		w.displays.Range(func(k, v any) bool {
			if k.(*dialog.State).ID == id {
				v.(context.CancelFunc)()
			}
			return true
		})
	}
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

// Display runs independently from final delivery. Check generation before
// each part, including when a reset raced the initial registration.
func (w *workers) display(ctx context.Context, b bot, s dialog.State) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	w.displays.Store(&s, cancel)
	defer w.displays.Delete(&s)
	q := db.New(w.pool)
	for _, m := range s.Display {
		telegram.Transcript(b.executor.Catalog, m.Seconds, m.Text, func(body string, offset int) bool {
			ok, err := q.CurrentGeneration(ctx, db.CurrentGenerationParams{ID: s.ID, Generation: s.Generation})
			if err != nil || !ok {
				return false
			}
			_, err = b.client.Send(ctx, config.Topic{ChatID: s.ChatID, TopicID: s.TopicID}, body, telegram.SendOptions{Silent: true, ReplyTo: &m.ID, QuoteOffset: offset})
			return err == nil
		})
	}
}
