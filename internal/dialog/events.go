package dialog

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

var ErrReconnect = errors.New("resume from the committed dialog cursor")

// Apply runs under the same lock as acceptance. If a clarification event
// beats its POST response the stream will resume after its ID is known.
func (s *State) Apply(ctx context.Context, q *db.Queries, p Policy, c *localize.Catalog, sid string, e orpheus.Event) error {
	if s.Session.ID != sid || s.Submit != nil {
		return ErrReconnect
	}
	seq, err := strconv.ParseUint(e.ID, 10, 63)
	if err != nil {
		return err
	}
	if s.EventCursor != nil {
		prev, err := strconv.ParseUint(*s.EventCursor, 10, 63)
		if err != nil {
			return err
		}
		if seq <= prev {
			return nil
		}
	}
	switch {
	case e.Run != nil && e.Run.ID.String() == s.Session.Latest.ID:
		if err := s.runEvent(ctx, q, c, e.Run); err != nil {
			return err
		}
	case e.Sandbox != nil:
		s.Session.SandboxState = string(e.Sandbox.State)
		if e.Sandbox.ID != nil {
			s.Session.SandboxID = *e.Sandbox.ID
		}
		if e.Sandbox.Workspace != nil {
			s.Session.Workspace = *e.Sandbox.Workspace
		}
	case e.Message != nil && e.Message.Role == api.User && e.Message.DeliveryStatus != nil:
		if err := s.deliveryEvent(ctx, q, c, e.Message); err != nil {
			return err
		}
	case e.Message != nil && e.Message.RunID.String() == s.Session.Latest.ID:
		m := e.Message
		if m.Role == api.Assistant && m.Kind != nil && strings.TrimSpace(m.Text) != "" {
			final := *m.Kind == api.Answer
			if final || *m.Kind == api.Progress && p.Workflow.SendCommentary && s.Active() && !s.Session.Answered && s.Cancel == nil {
				if final {
					if err := s.discardProgress(ctx, q); err != nil {
						return err
					}
				}
				// OpenCode can promote a progress item to an answer in place.
				id := m.ID
				if !final {
					id = uuid.NewSHA1(m.ID, []byte("telegram-progress"))
				}
				if err := delivery.Stage(ctx, q, s.Dialog, delivery.Source{Kind: "message", ID: id, RunID: m.RunID}, strings.ReplaceAll(m.Text, "\x00", "�"), final, s.Session.Anchor); err != nil {
					return err
				}
				s.Session.Answered = s.Session.Answered || final
			}
		}
	}
	s.EventCursor = &e.ID
	return s.Save(ctx, q)
}

func (s *State) runEvent(ctx context.Context, q *db.Queries, c *localize.Catalog, r *api.Run) error {
	// A /stop response can reach the dialog before older stream events.
	// Keep the terminal state and avoid a second stop acknowledgement.
	wasActive := s.Active()
	if !wasActive && terminal(api.RunStatus(s.Session.Latest.Status)) && !terminal(r.Status) {
		return nil
	}
	run := conversation.Run{ID: r.ID.String(), Status: string(r.Status)}
	if r.StopReason != nil {
		run.StopReason = string(*r.StopReason)
	}
	if r.Error != nil {
		run.ErrorCode = r.Error.Code
	}
	// The stream can lag behind the cancellation lookup even on terminal events.
	if r.Usage.TotalTokens > s.Session.RunTokens {
		s.Session.TotalTokens += r.Usage.TotalTokens - s.Session.RunTokens
		s.Session.RunTokens = r.Usage.TotalTokens
	}
	s.Session.Latest = run
	store.Wake(&s.Dialog, time.Now())
	if s.Active() {
		return nil
	}
	if err := s.discardProgress(ctx, q); err != nil {
		return err
	}
	if r.FinalMessage != nil && strings.TrimSpace(r.FinalMessage.Text) != "" && !s.Session.Answered {
		if err := delivery.Stage(ctx, q, s.Dialog, delivery.Source{Kind: "message", ID: r.FinalMessage.ID, RunID: r.ID}, strings.ReplaceAll(r.FinalMessage.Text, "\x00", "�"), true, s.Session.Anchor); err != nil {
			return err
		}
		s.Session.Answered = true
	}
	var key localize.Key
	switch {
	case s.Cancel != nil:
		s.Cancel = nil
	case run.StopReason == "token_limit":
		key = localize.BudgetExceeded
	case run.ErrorCode == "context_lost" || run.ErrorCode == "sandbox_lost":
		key = localize.SessionLost
	case r.Status == api.RunStatusCancelled && wasActive:
		switch api.RunStopReason(run.StopReason) {
		case api.RunTimeout:
			key = localize.RunTimeout
		case api.UserRequest:
			key = localize.RunStopped
		default:
			key = localize.RunCancelled
		}
	case r.Status == api.RunStatusFailed && !s.Session.Answered:
		key = localize.RunFailed
	}
	if err := s.notice(ctx, q, c, key, "run_status", r.ID, r.ID); err != nil {
		return err
	}
	pending, err := s.pending(ctx, q)
	if err != nil {
		return err
	}
	for _, f := range pending {
		if f.Ready || f.RunID != run.ID {
			continue
		}
		// The final run event can precede a delivery decision in the
		// same Orpheus transaction. Preserve the binding for that event.
		if run.Status == "completed" && run.StopReason == "" && !f.Transferred && !f.Withdrawn && f.Delivery != "rejected" && f.Delivery != "delivered" {
			f.Completed = true
			if err := s.track(ctx, q, f.From, &f); err != nil {
				return err
			}
			continue
		}
		if f.CanTransfer(run) {
			f.Ready = true
			if err := s.track(ctx, q, f.From, &f); err != nil {
				return err
			}
			continue
		}
		if !f.Withdrawn && f.Delivery != "delivered" && run.Status != "cancelled" {
			id, err := uuid.Parse(f.MessageID)
			if err != nil {
				return err
			}
			if err := s.notice(ctx, q, c, localize.Undelivered, "rejection", id, r.ID); err != nil {
				return err
			}
		}
		if err := s.track(ctx, q, f.From, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *State) deliveryEvent(ctx context.Context, q *db.Queries, c *localize.Catalog, m *api.Message) error {
	pending, err := s.pending(ctx, q)
	if err != nil {
		return err
	}
	for _, f := range pending {
		if f.Ready || f.MessageID != m.ID.String() || f.RunID != m.RunID.String() {
			continue
		}
		if *m.DeliveryStatus == api.MessageDeliveryStatusDelivered {
			return s.track(ctx, q, f.From, nil)
		}
		f.Delivery = string(*m.DeliveryStatus)
		f.ErrorCode = ""
		if m.Error != nil {
			f.ErrorCode = m.Error.Code
		}
		if f.Completed && f.Delivery == "rejected" {
			if !f.CanTransfer(conversation.Run{ID: f.RunID, Status: "completed"}) {
				if err := s.notice(ctx, q, c, localize.Undelivered, "rejection", m.ID, m.RunID); err != nil {
					return err
				}
				return s.track(ctx, q, f.From, nil)
			}
			f.Ready = true
			store.Wake(&s.Dialog, time.Now())
		}
		return s.track(ctx, q, f.From, &f)
	}
	return nil
}
