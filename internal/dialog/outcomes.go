package dialog

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

type followUp struct {
	SessionID uuid.UUID
	Key       uuid.UUID
	Completed bool
	Ready     bool
	conversation.Clarification
	From  int64
	Batch conversation.Batch
}

func (s State) notice(ctx context.Context, q *db.Queries, c *localize.Catalog, key localize.Key, kind string, id, runID uuid.UUID) error {
	if key == "" {
		return nil
	}
	text, err := c.Text(key, localize.Data{})
	if err != nil {
		return err
	}
	return delivery.Stage(ctx, q, s.Dialog, delivery.Source{Kind: kind, ID: id, RunID: runID}, text, false, 0)
}

// Rejected applies a remote refusal only to its own submission.
func (s *State) Rejected(ctx context.Context, q *db.Queries, c *localize.Catalog, id uuid.UUID, key localize.Key) error {
	if s.Submit == nil || s.Submit.Operation.Key != id {
		return nil
	}
	return s.reject(ctx, q, c, s.Submit.Batch, key, id)
}

// Planning failures have no operation key. Handle them in the transaction
// that selected the batch, before the dialog lock is released.
func (s *State) reject(ctx context.Context, q *db.Queries, c *localize.Catalog, b conversation.Batch, key localize.Key, id uuid.UUID) error {
	if err := q.ExcludeRequests(ctx, db.ExcludeRequestsParams{DialogID: s.ID, FirstSeq: b.First, LastSeq: b.Through}); err != nil {
		return err
	}
	if err := s.clearTransfer(ctx, q, b); err != nil {
		return err
	}
	var runID uuid.UUID
	if s.Submit != nil {
		runID = s.Submit.Operation.RunID
	}
	if err := s.notice(ctx, q, c, key, "rejection", id, runID); err != nil {
		return err
	}
	s.ProcessedThrough = max(s.ProcessedThrough, b.Through)
	s.Submit = nil
	store.Wake(&s.Dialog, time.Now())
	return nil
}

// Accepted binds the acknowledgment to its exact operation. It never
// resurrects a submission cleared by a control command.
func (s *State) Accepted(ctx context.Context, q *db.Queries, key uuid.UUID, a api.Accepted) error {
	sub := s.Submit
	if sub == nil || sub.Operation.Key != key {
		return nil
	}
	if err := s.clearTransfer(ctx, q, sub.Batch); err != nil {
		return err
	}
	switch {
	case sub.Operation.RunID != uuid.Nil:
		f := followUp{SessionID: a.SessionID, Key: key, Transferred: sub.Transfer, MessageID: a.MessageID.String(), RunID: a.RunID.String(), From: sub.From, Batch: sub.Batch}
		if err := s.track(ctx, q, sub.From, &f); err != nil {
			return err
		}
	default:
		// Once Latest changes, events for the previous run can no longer
		// stage its output. Pending multipart sends still own their receipts.
		if s.Session.Latest.ID != "" && s.Session.Latest.ID != a.RunID.String() {
			if err := q.RetireDeliveries(ctx, db.RetireDeliveriesParams{DialogID: s.ID, Generation: s.Generation, Rollover: true}); err != nil {
				return err
			}
		}
		if sub.Operation.SessionID == uuid.Nil {
			s.Session = Snapshot{ID: a.SessionID.String(), Namespace: sub.Operation.Namespace, Revision: sub.Revision, AllowMultipleRuns: true, MaxTokens: sub.MaxTokens, Target: sub.Target}
			s.EventCursor = nil
		}
		s.Session.Latest = conversation.Run{ID: a.RunID.String(), Status: "accepted"}
		s.Session.Anchor = sub.Batch.Anchor
		s.StartedRun = true
		s.Session.Answered = false
		s.Session.RunTokens = 0
	}
	s.ProcessedThrough = max(s.ProcessedThrough, sub.Batch.Through)
	s.Submit = nil
	store.Wake(&s.Dialog, time.Now())
	return nil
}

func (s State) track(ctx context.Context, q *db.Queries, seq int64, f *followUp) error {
	var body []byte
	if f != nil {
		data, err := json.Marshal(f)
		if err != nil {
			return err
		}
		body = data
	}
	return q.SetClarification(ctx, db.SetClarificationParams{DialogID: s.ID, Seq: seq, Clarification: body})
}

func (s State) pending(ctx context.Context, q *db.Queries) ([]followUp, error) {
	rows, err := q.PendingClarifications(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	out := make([]followUp, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal(r.Clarification, &out[i]); err != nil || out[i].From != r.Seq {
			return nil, errors.New("invalid clarification binding")
		}
	}
	return out, nil
}
