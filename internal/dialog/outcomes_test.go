package dialog

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

func queued(t *testing.T) (*db.Queries, State, *localize.Catalog) {
	t.Helper()
	return queuedPool(t, database(t))
}

func queuedPool(t *testing.T, pool *pgxpool.Pool) (*db.Queries, State, *localize.Catalog) {
	t.Helper()
	ctx := t.Context()
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	q := db.New(pool)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"}); err != nil {
		t.Fatal(err)
	}
	row, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 4; i++ {
		if err := store.Record(ctx, q, &row, 0, db.InsertMessageParams{TelegramMessageID: i, Body: "text", SentAt: time.Now(), IsTrigger: i != 2, AuthorID: new(int64(7))}, false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Load(row)
	if err != nil {
		t.Fatal(err)
	}
	return q, s, c
}

func TestOutcomes(t *testing.T) {
	ctx := t.Context()
	p := testPolicy(t)
	q, s, c := queued(t)
	op := orpheus.Operation{Key: uuid.New()}
	s.Submit = &Submission{Operation: op, Target: config.TagTarget{Profile: "test"}, Revision: p.Revision, MaxTokens: p.Workflow.MaxSessionTokens, Batch: conversation.Batch{First: 1, Through: 1, Anchor: 44}}
	a := api.Accepted{SessionID: uuid.New(), RunID: uuid.New(), MessageID: uuid.New()}
	if err := s.Accepted(ctx, q, uuid.New(), a); err != nil || s.ProcessedThrough != 0 {
		t.Fatal(err)
	}
	if err := s.Accepted(ctx, q, op.Key, a); err != nil || s.Session.MaxTokens != 10000 || s.Session.Target.Profile != "test" || s.ProcessedThrough != 1 || !s.Active() {
		t.Fatal(err)
	}
	if !s.StartedRun || s.Session.Anchor != 44 {
		t.Fatal(s)
	}
	s.StartedRun = false
	s.Session.Latest.Status = "running"
	op.RunID, op.SessionID, op.Key = a.RunID, a.SessionID, uuid.New()
	s.Submit = &Submission{Operation: op, From: 2, Batch: conversation.Batch{First: 3, Through: 3}}
	a.MessageID = uuid.New()
	if err := s.Accepted(ctx, q, op.Key, a); err != nil {
		t.Fatal(err)
	}
	pending, err := s.pending(ctx, q)
	if s.StartedRun || s.Session.Anchor != 44 || err != nil || len(pending) != 1 || pending[0].MessageID != a.MessageID.String() || s.ProcessedThrough != 3 {
		t.Fatal(pending, err)
	}
	s.Submit = &Submission{Operation: orpheus.Operation{Key: uuid.New()}, Batch: conversation.Batch{First: 4, Through: 4}}
	if err := s.Rejected(ctx, q, c, op.Key, localize.RequestRejected); err != nil || s.Submit == nil || s.ProcessedThrough != 3 {
		t.Fatal(err)
	}
	if err := s.Rejected(ctx, q, c, s.Submit.Operation.Key, localize.RequestRejected); err != nil {
		t.Fatal(err)
	}
	rows, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: s.ID, Through: 4})
	if err != nil || len(rows) != 3 || s.ProcessedThrough != 4 {
		t.Fatal(rows, err)
	}
	parts, err := q.DueParts(ctx, 10)
	if err != nil || len(parts) != 1 || parts[0].Kind != "rejection" || parts[0].IsFinal {
		t.Fatal(parts, err)
	}
}
