package dialog

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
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
func (c Cancellation) Advance(ctx context.Context, client *orpheus.Client) (*Cancellation, api.RunStatus, error) {
	op := &c.Operation
	if op.RunID == uuid.Nil {
		r, err := client.FindRun(ctx, *op)
		if err != nil {
			return &c, "", err
		}
		if r == nil {
			if c.Searched {
				return nil, "", nil
			}
			c.Searched = true
			return &c, "", nil
		}
		op.SessionID, op.RunID = r.SessionID, r.ID
		if terminal(r.Status) {
			return nil, r.Status, nil
		}
		if r.Status == api.RunStatusFinalizing || r.Status == api.RunStatusCancelling {
			c.Requested = true
			return &c, "", nil
		}
	}
	if c.Requested {
		r, err := client.Run(ctx, op.SessionID, op.RunID)
		if err != nil {
			return c.failure(err)
		}
		if terminal(r.Status) {
			return nil, r.Status, nil
		}
		return &c, "", nil
	}
	res, err := client.Cancel(ctx, op.SessionID, op.RunID)
	if err != nil {
		return c.failure(err)
	}
	if terminal(res.Status) {
		return nil, res.Status, nil
	}
	c.Requested = true
	return &c, "", nil
}

func (c Cancellation) failure(err error) (*Cancellation, api.RunStatus, error) {
	if e, ok := errors.AsType[*orpheus.Error](err); ok {
		switch {
		case e.Status == 404 && (e.Code == "run_not_found" || e.Code == "session_not_found"):
			return nil, "", nil
		case e.Status == 409 && e.Code == "run_not_cancellable":
			c.Requested = true
			return &c, "", nil
		}
	}
	return &c, "", err
}

func terminal(status api.RunStatus) bool {
	return status == api.RunStatusCompleted || status == api.RunStatusCancelled || status == api.RunStatusFailed
}

// FinishCancellation applies only to the same cancellation under the dialog lock.
func (s *State) FinishCancellation(prior Cancellation, next *Cancellation, status api.RunStatus) bool {
	if s.Cancel == nil || s.Cancel.Operation.Key != prior.Operation.Key || s.Cancel.Operation.RunID != prior.Operation.RunID {
		return false
	}
	s.Cancel = next
	if next == nil && s.Active() && s.Session.Latest.ID == prior.Operation.RunID.String() {
		if status == "" {
			status = api.RunStatusCancelled
		}
		s.Session.Latest.Status = string(status)
	}
	return next == nil
}
