package dialog

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

// The stream can end with run.updated before the final delivery event.
// Read only the unresolved clarification, outside the dialog transaction.
func (x *Executor) verifyDelivery(ctx context.Context, s State) (State, error) {
	f := s.verify
	rid, err := uuid.Parse(f.RunID)
	if err != nil {
		return s, err
	}
	m, err := x.Core.FindMessage(ctx, orpheus.Operation{Key: f.Key, SessionID: f.SessionID, RunID: rid})
	missing := false
	if err != nil {
		e, ok := errors.AsType[*orpheus.Error](err)
		if !ok || e.Status != 404 || (e.Code != "session_not_found" && e.Code != "run_not_found") {
			return s, err
		}
		missing = true
	}
	if m != nil && m.ID.String() != f.MessageID {
		return s, errors.New("mismatched delivery receipt")
	}
	return x.locked(ctx, s.ID, func(q *db.Queries, current *State) error {
		if current.Generation != s.Generation || current.Session.ID != s.Session.ID {
			return nil
		}
		pending, err := current.pending(ctx, q)
		if err != nil {
			return err
		}
		for _, candidate := range pending {
			if candidate.Key != f.Key || candidate.SessionID != f.SessionID || candidate.RunID != f.RunID || candidate.Ready || !candidate.Completed {
				continue
			}
			store.Wake(&current.Dialog, time.Now())
			if m != nil && m.DeliveryStatus != nil && (*m.DeliveryStatus == api.MessageDeliveryStatusDelivered || *m.DeliveryStatus == api.MessageDeliveryStatusRejected) {
				return current.deliveryEvent(ctx, q, x.Catalog, m)
			}
			if missing && current.Session.ID == f.SessionID.String() && current.Session.Latest.ID == f.RunID {
				current.Session.SandboxState = "unavailable"
			}
			// Never replay an uncertain delivery.
			id, err := uuid.Parse(f.MessageID)
			if err != nil {
				return err
			}
			if err := current.notice(ctx, q, x.Catalog, localize.Undelivered, "rejection", id, rid); err != nil {
				return err
			}
			return current.track(ctx, q, f.From, nil)
		}
		return nil
	})
}
