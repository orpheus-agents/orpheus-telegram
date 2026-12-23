package dialog

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/sandbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

type Policy struct {
	Workflow  config.Workflow
	Revision  string
	MaxBytes  int
	CanImport bool
	allowed   func(db.Message) bool
}

func NewPolicy(w config.Workflow, maxBytes int, canImport bool) (Policy, error) {
	rev, err := w.EffectiveRevision(sandbox.BeforeRun())
	if err != nil {
		return Policy{}, err
	}
	p := Policy{Workflow: w, Revision: rev, MaxBytes: maxBytes, CanImport: canImport}
	probe := State{BotID: 1, Workflow: w.ID, ChatID: 1, Generation: 1}
	_, err = probe.prepare(p, conversation.CreateSession, []db.Message{{Seq: 1, Part: 1, IsTrigger: true, TelegramMessageID: 1, Body: "x"}}, conversation.Batch{First: 1, Through: 1})
	if errors.Is(err, conversation.ErrOversize) {
		return Policy{}, fmt.Errorf("workflow %q: MAX_REQUEST_BYTES or context budget cannot fit a minimal session", w.ID)
	}
	return p, err
}

// Plan selects a single operation while the dialog is locked. The caller
// persists it before leaving the transaction. A nonzero batch returned
// with an error identifies the input to reject.
func (s *State) Plan(ctx context.Context, q *db.Queries, p Policy, now time.Time) (conversation.Batch, error) {
	if s.Cancel != nil || s.Submit != nil || p.Workflow.Draining {
		return conversation.Batch{}, nil
	}
	s.NextActionAt = nil
	s.verify = nil
	s.voice = nil
	if b, err := s.transfer(ctx, q, p); err != nil || b.First != 0 {
		return b, err
	}
	rows, err := q.TriggerPage(ctx, db.TriggerPageParams{DialogID: s.ID, ProcessedThrough: s.ProcessedThrough})
	if err != nil {
		return conversation.Batch{}, err
	}
	b := conversation.NextBatch(rows, p.Workflow.MessageBatchWindow)
	// Resolve possible triggers inside the first request's window before
	// freezing the text prefix, even if the cutoff passed during downtime.
	window := p.Workflow.MessageBatchWindow
	if s.LastSeq > s.ProcessedThrough && (b.First == 0 || window > 0) {
		m, err := q.FirstVoice(ctx, s.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return conversation.Batch{}, err
		}
		if err == nil && (b.First == 0 || !m.SentAt.After(rows[0].SentAt.Add(window))) {
			s.voice = &m
			store.Wake(&s.Dialog, now.Add(time.Second))
			return conversation.Batch{}, nil
		}
	}
	if b.First == 0 {
		return b, nil
	}
	// A revoked trigger must not select a profile or consume the
	// authorized requests' budget. Replan after excluding its position.
	if p.allowed != nil {
		for _, m := range rows {
			if m.Seq > b.Through {
				break
			}
			if !p.allowed(m) {
				store.Wake(&s.Dialog, now)
				if m.IsBot && m.AuthorID != nil && slices.Contains(p.Workflow.ContextBotIDs, *m.AuthorID) {
					return conversation.Batch{}, q.DemoteBotTrigger(ctx, db.DemoteBotTriggerParams{DialogID: s.ID, Seq: m.Seq, AuthorID: m.AuthorID})
				}
				return conversation.Batch{}, q.ExcludeRequests(ctx, db.ExcludeRequestsParams{DialogID: s.ID, FirstSeq: m.Seq, LastSeq: m.Seq})
			}
		}
	}
	album, err := q.UnfinishedAlbum(ctx, db.UnfinishedAlbumParams{DialogID: s.ID, ProcessedThrough: s.ProcessedThrough, Through: b.Through})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return conversation.Batch{}, err
	}
	if album != nil && album.After(b.ReadyAt) {
		b.ReadyAt = *album
	}
	if now.Before(b.ReadyAt) {
		store.Wake(&s.Dialog, b.ReadyAt)
		return b, nil
	}
	action := s.Session.Next(p.Revision, false)
	if action == conversation.Wait {
		return b, nil
	}
	if action == conversation.CreateSession {
		rows, err = q.History(ctx, db.HistoryParams{DialogID: s.ID, Through: b.Through})
		if err != nil {
			return conversation.Batch{}, err
		}
		slices.Reverse(rows)
	} else {
		rows, err = q.InputWindow(ctx, db.InputWindowParams{DialogID: s.ID, ProcessedThrough: s.ProcessedThrough, Through: b.Through})
		if err != nil {
			return conversation.Batch{}, err
		}
		slices.Reverse(rows)
	}
	op, err := s.prepare(p, action, rows, b)
	if err != nil && !errors.Is(err, conversation.ErrOversize) && !errors.Is(err, conversation.ErrProfileRemoved) && !errors.Is(err, conversation.ErrConflictingTags) {
		return conversation.Batch{}, err
	}
	s.Submit = op
	return b, err
}

func (s State) prepare(p Policy, action conversation.Operation, rows []db.Message, b conversation.Batch) (*Submission, error) {
	target, err := conversation.Target(p.Workflow, s.Session.Target, b.Tags)
	if err != nil {
		return nil, err
	}
	// History can predate the current workflow or the bot allowlists.
	allowedBot := func(id int64) bool {
		return slices.Contains(p.Workflow.TriggerBotIDs, id) || slices.Contains(p.Workflow.ContextBotIDs, id)
	}
	var required map[int64]bool
	for i := range rows {
		m := &rows[i]
		if m.IsBot && !m.Outgoing && (m.AuthorID == nil || !allowedBot(*m.AuthorID)) {
			m.Excluded = true
		}
		if len(m.ReplyContext) != 0 {
			var quote telegram.Quote
			if err := json.Unmarshal(m.ReplyContext, &quote); err != nil {
				return nil, err
			}
			if quote.Media == "voice" {
				if required == nil {
					required = map[int64]bool{}
				}
				required[m.TelegramMessageID] = true
			}
			if quote.BotID != 0 && quote.BotID != s.BotID && !allowedBot(quote.BotID) {
				m.ReplyContext = nil
			}
		}
	}
	// Both the token estimate and the serialized request can reject a
	// batch. Retry once without optional quotes before rejecting the trigger.
	sub, err := s.fit(p, action, rows, b, target)
	if !errors.Is(err, conversation.ErrOversize) {
		return sub, err
	}
	removed := false
	for i := range rows {
		if len(rows[i].ReplyContext) > 0 && !required[rows[i].TelegramMessageID] {
			rows[i].ReplyContext = nil
			removed = true
		}
	}
	if !removed {
		return nil, err
	}
	return s.fit(p, action, rows, b, target)
}

func (s State) fit(p Policy, action conversation.Operation, rows []db.Message, b conversation.Batch, target config.TagTarget) (*Submission, error) {
	rows, err := conversation.Window(rows, b, p.Workflow.InitialContextTokens)
	if slices.ContainsFunc(rows, func(m db.Message) bool { return m.Excluded }) {
		rows = slices.DeleteFunc(slices.Clone(rows), func(m db.Message) bool { return m.Excluded })
	}
	if err != nil {
		return nil, err
	}
	in := orpheus.Input{ExternalKey: fmt.Sprintf("%d/%s/%d/%d/%d", s.BotID, s.Workflow, s.ChatID, s.TopicID, s.Generation), Target: target, BeforeRun: sandbox.BeforeRun()}
	if action != conversation.CreateSession {
		in.SessionID, err = uuid.Parse(s.Session.ID)
		if err != nil {
			return nil, err
		}
	}
	if action == conversation.Clarify {
		in.RunID, err = uuid.Parse(s.Session.Latest.ID)
		if err != nil {
			return nil, err
		}
	}
	for len(rows) > 0 {
		manifest, refs, err := attachments(s.BotID, p.Workflow, rows)
		if err != nil {
			return nil, err
		}
		in.Messages, err = conversation.Render(rows, b, action == conversation.Clarify, refs)
		if err != nil {
			return nil, err
		}
		in.FileManifest, err = manifest.Encode()
		if err != nil {
			return nil, err
		}
		if len(in.FileManifest) <= 64<<10 {
			op, err := orpheus.Prepare(p.Workflow, in, p.MaxBytes)
			if err == nil {
				sub := &Submission{Operation: op, MaxTokens: p.Workflow.MaxSessionTokens, From: rows[0].Seq, Batch: b, Target: target, Revision: p.Revision}
				if action == conversation.Clarify && len(manifest.Files) > 0 {
					if !p.CanImport {
						return nil, nil
					}
					sub.Import = &manifest
				}
				return sub, nil
			}
			if e, ok := errors.AsType[*orpheus.Error](err); !ok || e.Status != 413 {
				return nil, err
			}
		}
		// The actual serialized body can exceed the estimate. Remove whole
		// historical positions, retaining all requested messages.
		oldest := rows[0].Seq
		if oldest >= b.First {
			break
		}
		for len(rows) > 0 && rows[0].Seq == oldest {
			rows = rows[1:]
		}
	}
	return nil, conversation.ErrOversize
}

func attachments(bot int64, w config.Workflow, rows []db.Message) (sandbox.Manifest, map[int64]string, error) {
	m := sandbox.Manifest{BotID: bot, Batch: uuid.NewString(), Limit: w.Files.MaxBatchBytes, Timeout: w.HookTimeoutSeconds}
	refs := make(map[int64]string)
	for _, r := range rows {
		if len(r.Attachments) == 0 {
			continue
		}
		var f telegram.File
		if err := json.Unmarshal(r.Attachments, &f); err != nil {
			return m, nil, err
		}
		m.Files = append(m.Files, sandbox.Attachment{MessageID: r.TelegramMessageID, FileID: f.ID, Name: f.Name, Size: f.Size, Limit: f.Limit(w.Files)})
		refs[r.TelegramMessageID] = m.Reference(r.TelegramMessageID)
	}
	return m, refs, nil
}
