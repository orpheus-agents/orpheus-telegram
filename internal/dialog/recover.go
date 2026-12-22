package dialog

import (
	"context"
	"time"

	"github.com/google/uuid"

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
	if err := q.DiscardStaleProgress(ctx); err != nil {
		return err
	}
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

// SessionMissing handles a typed session_not_found from a stream. Ignore
// stale watchers and let pending admissions resolve their own outcomes.
func (x *Executor) SessionMissing(ctx context.Context, watched State) error {
	_, err := x.locked(ctx, watched.ID, func(q *db.Queries, s *State) error {
		if s.Generation != watched.Generation || s.Session.ID != watched.Session.ID || s.Session.Latest.ID != watched.Session.Latest.ID || !s.Active() || s.Cancel != nil || s.Submit != nil {
			return nil
		}
		id, err := uuid.Parse(s.Session.Latest.ID)
		if err != nil {
			return err
		}
		s.Session.SandboxState = "unavailable"
		return s.runEvent(ctx, q, x.Catalog, &api.Run{ID: id, Status: api.RunStatusFailed, Error: &api.Error{Code: "context_lost"}, Usage: api.Usage{TotalTokens: s.Session.RunTokens}})
	})
	return err
}
