package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

// Prune keeps a bounded history before the first protected position.
// A backlog can grow temporarily. Never prune the middle of an album or
// a clarification whose delivery has not been resolved.
func Prune(ctx context.Context, q *db.Queries, d db.Dialog, tokens int, now time.Time) error {
	if len(d.PendingOperation) != 0 {
		return nil
	}
	pos, err := q.ProtectedPosition(ctx, db.ProtectedPositionParams{DialogID: d.ID, ProcessedThrough: d.ProcessedThrough, ReadyAt: &now})
	if errors.Is(err, pgx.ErrNoRows) {
		pos = d.LastSeq + 1
	} else if err != nil {
		return err
	}
	rows, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: d.ID, Through: pos - 1})
	if err != nil {
		return err
	}
	slices.Reverse(rows)
	keep, err := conversation.Window(rows, conversation.Batch{}, tokens)
	if err != nil {
		return err
	}
	if len(keep) > 0 {
		pos = keep[0].Seq
	}
	if pos <= 1 {
		return nil
	}
	for {
		deleted, err := q.TrimMessages(ctx, db.TrimMessagesParams{DialogID: d.ID, Through: pos - 1})
		if err != nil || deleted < 256 {
			return err
		}
	}
}
