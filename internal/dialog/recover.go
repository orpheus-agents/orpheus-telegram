package dialog

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

// Recover runs after validation and before polling. It walks routing keys
// in primary-key order without loading message history or operation bodies.
// A removed bot uses an executor with no routes, for cancellation only.
func Recover(ctx context.Context, pool *pgxpool.Pool, executor func(int64) *Executor) error {
	q := db.New(pool)
	var after int64
	for {
		rows, err := q.RecoveryPage(ctx, after)
		if err != nil {
			return err
		}
		for _, row := range rows {
			after = row.ID
			x := executor(row.BotID)
			s := State{ChatID: row.ChatID, TopicID: row.TopicID}
			w, _ := x.resolve(s, config.Sender{ID: row.ChatID})
			if w != row.Workflow && (row.LastSeq > 0 || row.HasSession || row.Submitting) {
				current, err := x.locked(ctx, row.ID, func(q *db.Queries, s *State) error {
					_, err := s.Stop(ctx, q, true, time.Now())
					return err
				})
				if err != nil {
					return err
				}
				if current.Cancel != nil {
					x.Capacity.reserve(row.ID, row.Workflow, 0)
				}
				continue
			}
			if row.Submitting || row.Cancelling || row.Status != "" && !terminal(api.RunStatus(row.Status)) {
				x.Capacity.reserve(row.ID, row.Workflow, 0)
				if err := q.WakeDialog(ctx, row.ID); err != nil {
					return err
				}
			}
		}
		if len(rows) < 256 {
			return nil
		}
	}
}
