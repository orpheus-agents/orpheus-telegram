package dialog

import (
	"context"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

// Compact runs after a delivery attempt or terminal event. The cursor
// and run status are already committed. A later replay cannot re-stage
// the same event. Keep all parts while any retry remains scheduled.
func (x *Executor) Compact(ctx context.Context, id int64) error {
	_, err := x.locked(ctx, id, func(q *db.Queries, s *State) error {
		if !s.Active() && s.Submit == nil {
			if err := q.RetireDeliveries(ctx, db.RetireDeliveriesParams{DialogID: s.ID, Generation: s.Generation}); err != nil {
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
