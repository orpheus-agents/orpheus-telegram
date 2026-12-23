package dialog

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/orpheus-agents/orpheus-telegram/internal/agentbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/sandbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

type Executor struct {
	Capacity *Capacity
	DB       *pgxpool.Pool
	Core     *orpheus.Client
	Catalog  *localize.Catalog
	Routes   *config.Routes
	Policies map[string]Policy
	Telegram interface {
		Download(context.Context, string, int64, int64) ([]byte, error)
	}
	Voice *VoiceWorker
	Box   interface {
		Import(context.Context, agentbox.Target, sandbox.Manifest, sandbox.Download) error
	}
}

func (x *Executor) locked(ctx context.Context, id int64, fn func(*db.Queries, *State) error) (State, error) {
	var s State
	err := pgx.BeginFunc(ctx, x.DB, func(tx pgx.Tx) error {
		q := db.New(tx)
		row, err := q.LockDialogByID(ctx, id)
		if err != nil {
			return err
		}
		s, err = Load(row)
		if err != nil {
			return err
		}
		if err := fn(q, &s); err != nil {
			return err
		}
		return s.Save(ctx, q)
	})
	return s, err
}

func (x *Executor) resolve(s State, sender config.Sender) (string, bool) {
	kind := "supergroup"
	if s.ChatID > 0 {
		kind = "private"
	}
	if x.Routes == nil {
		return "", false
	}
	return x.Routes.Resolve(kind, config.Topic{ChatID: s.ChatID, TopicID: s.TopicID}, sender)
}

func (p Policy) revoked(ctx context.Context, q *db.Queries, s State, b conversation.Batch) (bool, error) {
	rows, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: s.ID, ProcessedThrough: b.First - 1, Through: b.Through})
	if err != nil {
		return false, err
	}
	found := false
	for _, m := range rows {
		if m.IsTrigger {
			if !p.allowed(m) {
				return true, nil
			}
			found = true
		}
	}
	return !found, nil
}

// Step is serialized per dialog by the scheduler. Ingestion and event
// commits may proceed during any network call. Compare operation IDs
// again before committing a result.
func (x *Executor) Step(ctx context.Context, id int64) (State, error) {
	return x.StepWithDrain(ctx, ctx, id)
}

// StepWithDrain lets a paid request finish after admission stops. Both
// contexts are cancelled on a dialog interrupt or lost ownership.
func (x *Executor) StepWithDrain(ctx, drain context.Context, id int64) (State, error) {
	s, err := x.step(ctx, drain, id)
	if s.ID == id && !s.Active() && s.Submit == nil && s.Cancel == nil {
		x.Capacity.release(id)
	}
	return s, err
}

func (x *Executor) step(ctx, drain context.Context, id int64) (State, error) {
	var allowed, acquired bool

	now := time.Now()
	s, err := x.locked(ctx, id, func(q *db.Queries, s *State) error {
		s.NextActionAt = nil
		p := x.Policies[s.Workflow]
		if s.Cancel != nil {
			store.Wake(&s.Dialog, now.Add(time.Second))
			return nil
		}
		if p.Workflow.Draining {
			if s.Submit != nil || s.LastSeq > s.ProcessedThrough {
				store.Wake(&s.Dialog, now.Add(time.Minute))
			}
			return nil
		}
		existing := s.Submit != nil
		retrying := existing && s.Submit.Started
		p.allowed = func(m db.Message) bool {
			if m.AuthorID == nil {
				return false
			}
			w, ok := x.resolve(*s, config.Sender{ID: *m.AuthorID, IsBot: m.IsBot})
			return ok && w == s.Workflow
		}
		b, err := s.Plan(ctx, q, p, now)
		switch {
		case errors.Is(err, conversation.ErrOversize):
			return s.reject(ctx, q, x.Catalog, b, localize.TooLarge, uuid.New())
		case errors.Is(err, conversation.ErrProfileRemoved):
			return s.reject(ctx, q, x.Catalog, b, localize.ProfileRemoved, uuid.New())
		case errors.Is(err, conversation.ErrConflictingTags):
			return s.reject(ctx, q, x.Catalog, b, localize.Conflict, uuid.New())
		case err != nil:
			return err
		}
		if s.verify != nil {
			store.Wake(&s.Dialog, now.Add(3*time.Second))
			return nil
		}
		if s.Submit != nil {
			if existing || s.Submit.Transfer {
				revoked, err := p.revoked(ctx, q, *s, s.Submit.Batch)
				if err != nil {
					return err
				}
				if revoked {
					if retrying {
						op := s.Submit.Operation
						op.Body = nil
						s.Cancel = &Cancellation{Operation: op}
					}
					return s.Rejected(ctx, q, x.Catalog, s.Submit.Operation.Key, "")
				}
			}
			allowed, acquired = x.Capacity.reserve(id, s.Workflow, p.Workflow.MaxConcurrentRuns)
			if !allowed {
				if !existing {
					s.Submit = nil
				}
				store.Wake(&s.Dialog, now.Add(time.Second))
				return nil
			}
			// Commit the dispatch decision before any POST can leave.
			s.Submit.Started = true
			store.Wake(&s.Dialog, now.Add(3*time.Second))
		}
		return nil
	})
	if err != nil {
		if acquired {
			x.Capacity.release(id)
		}
		return State{}, err
	}
	if s.voice != nil {
		return x.processVoice(ctx, drain, s, *s.voice)
	}
	if s.verify != nil {
		return x.verifyDelivery(ctx, s)
	}
	if s.Cancel != nil {
		next, run, err := s.Cancel.Advance(ctx, x.Core, s.Active())
		if err != nil {
			return s, err
		}
		return x.locked(ctx, id, func(q *db.Queries, current *State) error {
			if next == nil {
				store.Wake(&current.Dialog, time.Now())
			}
			return current.finishCancellation(ctx, q, x.Catalog, *s.Cancel, next, run)
		})
	}
	p := x.Policies[s.Workflow]
	if !allowed || s.Submit == nil || p.Workflow.Draining {
		return s, nil
	}
	sub := s.Submit
	op := sub.Operation
	if sub.Revision != p.Revision {
		return x.reconcile(ctx, s)
	}
	if sub.Import != nil {
		current := func(ctx context.Context) (bool, error) {
			return db.New(x.DB).CurrentSubmission(ctx, db.CurrentSubmissionParams{ID: id, Generation: s.Generation, OperationKey: op.Key.String()})
		}
		target := agentbox.Target{ID: s.Session.SandboxID, Workspace: s.Session.Workspace, Check: func(ctx context.Context) (bool, error) {
			if ok, err := current(ctx); err != nil || !ok {
				return false, err
			}
			r, err := x.Core.Run(ctx, op.SessionID, op.RunID)
			return r.Status == api.RunStatusRunning, err
		}}
		if x.Box == nil {
			return x.reconcile(ctx, s)
		}
		if err := x.Box.Import(ctx, target, *sub.Import, x.Telegram.Download); err != nil {
			if ok, e := current(ctx); e != nil || !ok {
				return State{}, e
			}
			if !errors.Is(err, agentbox.ErrInactive) {
				return s, err
			}
			return x.reconcile(ctx, s)
		}
		if ok, err := current(ctx); err != nil || !ok {
			return State{}, err
		}
	}
	if ctx.Err() != nil {
		return s, ctx.Err()
	}
	accepted, sendErr := x.Core.Submit(ctx, op)
	if sendErr != nil {
		e, ok := errors.AsType[*orpheus.Error](sendErr)
		if !ok || e.Status >= 500 || e.Status < 400 || e.Status == 429 || e.Status == 408 {
			return s, sendErr
		}
		if e.Code == "session_busy" {
			return s, sendErr
		}
		if e.Code == "run_not_accepting_messages" {
			return x.reconcile(ctx, s)
		}
	}
	return x.locked(ctx, id, func(q *db.Queries, current *State) error {
		if current.Submit == nil || current.Submit.Operation.Key != op.Key {
			return nil
		}
		if sendErr == nil {
			return x.accept(ctx, q, current, accepted)
		}
		e, _ := errors.AsType[*orpheus.Error](sendErr)
		switch e.Code {
		case "session_unavailable", "token_limit_exceeded", "multiple_runs_not_allowed", "session_not_found":
			if op.SessionID != uuid.Nil {
				current.Session.SandboxState = "unavailable"
				if e.Code == "session_not_found" {
					current.Session.Latest.Status = "failed"
					if err := current.discardProgress(ctx, q); err != nil {
						return err
					}
				}
				current.Submit = nil
				store.Wake(&current.Dialog, time.Now())
				return nil
			}
		}
		key := localize.RequestRejected
		if e.Status == 413 {
			key = localize.TooLarge
		}
		return current.Rejected(ctx, q, x.Catalog, op.Key, key)
	})
}

// Both the POST and the recovery lookup can confirm the first admission.
// Capture transcripts before advancing the cursor releases history for pruning.
func (x *Executor) accept(ctx context.Context, q *db.Queries, s *State, a api.Accepted) error {
	sub := s.Submit
	v := x.Policies[s.Workflow].Workflow.Voice
	if !sub.Transfer && v.Enabled() && v.ShowTranscription {
		rows, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: s.ID, ProcessedThrough: sub.Batch.First - 1, Through: sub.Batch.Through})
		if err != nil {
			return err
		}
		for _, m := range rows {
			if m.VoiceSeconds > 0 && m.IsTrigger && len(m.ForwardOrigin) == 0 {
				s.Display = append(s.Display, Transcript{ID: m.TelegramMessageID, Seconds: m.VoiceSeconds, Text: m.Body})
			}
		}
	}
	return s.Accepted(ctx, q, sub.Operation.Key, a)
}

func (x *Executor) reconcile(ctx context.Context, s State) (State, error) {
	op := s.Submit.Operation
	var a api.Accepted
	if op.RunID != uuid.Nil {
		m, err := x.Core.FindMessage(ctx, op)
		if err != nil {
			return s, err
		}
		if m != nil {
			a = api.Accepted{SessionID: m.SessionID, RunID: m.RunID, MessageID: m.ID}
		}
	} else {
		r, err := x.Core.FindRun(ctx, op)
		if err != nil {
			return s, err
		}
		if r != nil {
			a = api.Accepted{SessionID: r.SessionID, RunID: r.ID}
		}
	}
	return x.locked(ctx, s.ID, func(q *db.Queries, current *State) error {
		if current.Submit == nil || current.Submit.Operation.Key != op.Key {
			return nil
		}
		if a.RunID != uuid.Nil {
			return x.accept(ctx, q, current, a)
		}
		if op.RunID == uuid.Nil {
			// A changed workflow must not replay old credentials or open a
			// second session on a new key after an uncertain admission.
			if !current.Submit.Searched {
				current.Submit.Searched = true
				store.Wake(&current.Dialog, time.Now().Add(3*time.Second))
				return nil
			}
			return current.Rejected(ctx, q, x.Catalog, op.Key, localize.RequestRejected)
		}
		current.Submit = nil
		if current.Active() && current.Session.Latest.ID == op.RunID.String() {
			current.Session.Latest.Status = "finalizing"
		}
		store.Wake(&current.Dialog, time.Now())
		return nil
	})
}
