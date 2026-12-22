package dialog

import (
	"context"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

// Compact runs after a delivery attempt or terminal event. Keep run
// receipts until the next acceptance. Newer event IDs can still refer
// to the same message or terminal run.
func (x *Executor) Compact(ctx context.Context, id int64) error {
	_, err := x.locked(ctx, id, func(q *db.Queries, s *State) error {
		if !s.Active() && s.Submit == nil {
			if err := q.RetireDeliveries(ctx, db.RetireDeliveriesParams{DialogID: s.ID, Generation: s.Generation, Rollover: s.Session.Latest.ID == ""}); err != nil {
				return err
			}
		}
		if p, ok := x.Policies[s.Workflow]; ok {
			return store.Prune(ctx, q, s.Dialog, p.Workflow.InitialContextTokens, time.Now())
		}
		return nil
	})
	return err
}
