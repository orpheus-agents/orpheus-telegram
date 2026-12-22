package dialog

import (
	"context"
	"slices"

	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

// transfer precedes all fresh input. Keep the original tracking row until
// acceptance or a definitive refusal so a session replacement can replan
// the same transfer. The durable submission owns all network retries.
func (s *State) transfer(ctx context.Context, q *db.Queries, p Policy) (conversation.Batch, error) {
	pending, err := s.pending(ctx, q)
	if err != nil {
		return conversation.Batch{}, err
	}
	for _, f := range pending {
		if !f.Ready {
			if f.Completed {
				// The stream may close immediately after the terminal event.
				// Reconcile just this message before starting a successor.
				s.verify = &f
				return f.Batch, nil
			}
			continue
		}
		b := f.Batch
		action := s.Session.Next(p.Revision, false)
		if action == conversation.Wait {
			return b, nil
		}
		var rows []db.Message
		if action == conversation.CreateSession {
			rows, err = q.History(ctx, db.HistoryParams{DialogID: s.ID, Through: b.Through})
		} else {
			rows, err = q.InputWindow(ctx, db.InputWindowParams{DialogID: s.ID, ProcessedThrough: f.From - 1, Through: b.Through})
		}
		if err != nil {
			return conversation.Batch{}, err
		}
		slices.Reverse(rows)
		sub, err := s.prepare(p, action, rows, b)
		if err != nil || sub == nil {
			return b, err
		}
		sub.Transfer = true
		s.Submit = sub
		return b, nil
	}
	return conversation.Batch{}, nil
}

func (s State) clearTransfer(ctx context.Context, q *db.Queries, b conversation.Batch) error {
	if b.First > s.ProcessedThrough {
		return nil
	}
	pending, err := s.pending(ctx, q)
	if err != nil {
		return err
	}
	for _, f := range pending {
		if f.Ready && f.Batch.First == b.First {
			return s.track(ctx, q, f.From, nil)
		}
	}
	return nil
}
