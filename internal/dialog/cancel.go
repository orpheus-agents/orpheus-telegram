package dialog

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

type Cancellation struct {
	Operation orpheus.Operation
	Searched  bool
	Requested bool
}

// Advance executes outside the dialog transaction, after any previous
// Submit call has returned. A nil successor releases queued input.
// A non-nil successor must be persisted and retried after a delay.
func (c Cancellation) Advance(ctx context.Context, client *orpheus.Client, keepOutput bool) (*Cancellation, *api.Run, error) {
	op := &c.Operation
	if op.RunID == uuid.Nil {
		r, err := client.FindRun(ctx, *op)
		if err != nil {
			return &c, nil, err
		}
		if r == nil {
			if c.Searched {
				return nil, nil, nil
			}
			c.Searched = true
			return &c, nil, nil
		}
		op.SessionID, op.RunID = r.SessionID, r.ID
		if terminal(r.Status) {
			return nil, r, nil
		}
		if r.Status == api.RunStatusFinalizing || r.Status == api.RunStatusCancelling {
			c.Requested = true
			return &c, nil, nil
		}
	}
	if c.Requested {
		r, err := client.Run(ctx, op.SessionID, op.RunID)
		if err != nil {
			return c.failure(err)
		}
		if terminal(r.Status) {
			return nil, &r, nil
		}
		return &c, nil, nil
	}
	res, err := client.Cancel(ctx, op.SessionID, op.RunID)
	if err != nil {
		return c.failure(err)
	}
	// POST returns only a status. Poll once more for the answer and usage
	// unless the dialog was reset or never adopted the run.
	if terminal(res.Status) && !keepOutput {
		return nil, nil, nil
	}
	c.Requested = true
	return &c, nil, nil
}

func (c Cancellation) failure(err error) (*Cancellation, *api.Run, error) {
	if e, ok := errors.AsType[*orpheus.Error](err); ok {
		switch {
		case e.Status == 404 && (e.Code == "run_not_found" || e.Code == "session_not_found"):
			return nil, nil, nil
		case e.Status == 409 && e.Code == "run_not_cancellable":
			c.Requested = true
			return &c, nil, nil
		}
	}
	return &c, nil, err
}

func terminal(status api.RunStatus) bool {
	return status == api.RunStatusCompleted || status == api.RunStatusCancelled || status == api.RunStatusFailed
}

// Commit a poll result only if the stream or a reset has not superseded it.
func (s *State) finishCancellation(ctx context.Context, q *db.Queries, c *localize.Catalog, prior Cancellation, next *Cancellation, run *api.Run) error {
	if s.Cancel == nil || s.Cancel.Operation.Key != prior.Operation.Key || s.Cancel.Operation.RunID != prior.Operation.RunID {
		return nil
	}
	if next == nil && s.Active() && s.Session.Latest.ID == prior.Operation.RunID.String() {
		if run != nil {
			return s.runEvent(ctx, q, c, run)
		}
		s.Session.Latest.Status = string(api.RunStatusCancelled)
	}
	s.Cancel = next
	return nil
}
