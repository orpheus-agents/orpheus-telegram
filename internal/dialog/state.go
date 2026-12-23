// Package dialog coordinates a locked conversation and its durable work.
package dialog

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/sandbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

type Transcript struct {
	ID      int64
	Seconds int
	Text    string
}

type State struct {
	Display    []Transcript // Only returned to the worker on first admission.
	StartedRun bool         // Set only by a new admission, never restored from storage.
	voice      *db.Message
	verify     *followUp // Derived from persisted clarification rows on each planning pass.
	db.Dialog
	Session Snapshot
	Submit  *Submission
	Cancel  *Cancellation
}

type Snapshot struct {
	conversation.Session
	Target               config.TagTarget
	SandboxID, Workspace string
	RunTokens            int64
	Anchor               int64
	Answered             bool
}

type Submission struct {
	MaxTokens int64
	Transfer  bool
	Started   bool
	Searched  bool
	Import    *sandbox.Manifest
	From      int64
	Operation orpheus.Operation
	Batch     conversation.Batch
	Target    config.TagTarget
	Revision  string
}

func Load(row db.Dialog) (State, error) {
	s := State{Dialog: row}
	for _, v := range []struct {
		raw []byte
		dst any
	}{{row.SessionState, &s.Session}, {row.PendingOperation, &s.Submit}, {row.PendingCancel, &s.Cancel}} {
		if len(v.raw) > 0 {
			if err := json.Unmarshal(v.raw, v.dst); err != nil {
				return State{}, errors.New("invalid persisted dialog state")
			}
		}
	}
	return s, nil
}

func (s State) Save(ctx context.Context, q *db.Queries) error {
	var err error
	s.SessionState, s.PendingOperation, s.PendingCancel = nil, nil, nil
	if s.Session != (Snapshot{}) {
		s.SessionState, err = json.Marshal(s.Session)
		if err != nil {
			return err
		}
	}
	if s.Submit != nil {
		s.PendingOperation, err = json.Marshal(s.Submit)
		if err != nil {
			return err
		}
	}
	if s.Cancel != nil {
		s.PendingCancel, err = json.Marshal(s.Cancel)
		if err != nil {
			return err
		}
	}
	return store.Save(ctx, q, s.Dialog)
}

func (s State) FrozenThrough() int64 {
	if s.Submit != nil {
		return max(s.ProcessedThrough, s.Submit.Batch.Through)
	}
	return s.ProcessedThrough
}

func (s State) Active() bool {
	switch s.Session.Latest.Status {
	case "completed", "failed", "cancelled", "":
		return false
	default:
		return true
	}
}

func (s State) Status() (localize.Key, localize.Data) {
	if s.Session.ID == "" {
		return localize.NoSession, localize.Data{}
	}
	return localize.Status, localize.Data{Profile: s.Session.Target.Profile, Active: s.Active(), Tokens: s.Session.TotalTokens, Limit: s.Session.MaxTokens}
}

// Stop persists only the cancellation address. A stale sender can no
// longer resume its POST. Repeated resets retain an unresolved cancellation.
func (s *State) Stop(ctx context.Context, q *db.Queries, reset bool, now time.Time) (localize.Key, error) {
	key := localize.NoRun
	if s.Active() {
		sid, err := uuid.Parse(s.Session.ID)
		if err != nil {
			return "", err
		}
		rid, err := uuid.Parse(s.Session.Latest.ID)
		if err != nil {
			return "", err
		}
		if s.Cancel == nil {
			s.Cancel = &Cancellation{Operation: orpheus.Operation{SessionID: sid, RunID: rid}}
		}
	} else if s.Submit != nil && s.Submit.Started && s.Cancel == nil {
		op := s.Submit.Operation
		op.Body = nil
		s.Cancel = &Cancellation{Operation: op}
	}
	if reset {
		if err := q.ClearMessages(ctx, s.ID); err != nil {
			return "", err
		}
		if err := q.ClearDeliveries(ctx, db.ClearDeliveriesParams{DialogID: s.ID, Generation: s.Generation}); err != nil {
			return "", err
		}
		s.Generation++
		s.LastSeq, s.ProcessedThrough = 0, 0
		s.Session = Snapshot{}
		s.EventCursor = nil
		key = localize.NewDialog
	} else {
		if err := s.discardProgress(ctx, q); err != nil {
			return "", err
		}
		pending, err := s.pending(ctx, q)
		if err != nil {
			return "", err
		}
		for _, f := range pending {
			if err := s.track(ctx, q, f.From, nil); err != nil {
				return "", err
			}
		}
		count, err := q.WithdrawQueued(ctx, db.WithdrawQueuedParams{DialogID: s.ID, ProcessedThrough: s.ProcessedThrough})
		if err != nil {
			return "", err
		}
		if s.Cancel != nil || count > 0 {
			key = localize.Stopping
		}
	}
	s.Submit = nil
	s.NextActionAt = nil
	if s.Cancel != nil {
		store.Wake(&s.Dialog, now)
	}
	return key, nil
}

// Only one run owns a dialog at a time. Keep final answers and notices.
func (s State) discardProgress(ctx context.Context, q *db.Queries) error {
	return q.DiscardProgress(ctx, db.DiscardProgressParams{DialogID: s.ID, Generation: s.Generation})
}
