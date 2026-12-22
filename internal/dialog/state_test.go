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
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.Schema(t)
	if err := migrations.Run(t.Context(), dsn, "up"); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestStopAndReset(t *testing.T) {
	pool := database(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"}); err != nil {
		t.Fatal(err)
	}
	load := func() State {
		t.Helper()
		d, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"})
		if err != nil {
			t.Fatal(err)
		}
		s, err := Load(d)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := load()
	if key, _ := s.Status(); key != localize.NoSession {
		t.Fatal(key)
	}
	now := time.Now()
	for id := int64(1); id <= 3; id++ {
		if err := store.Record(ctx, q, &s.Dialog, s.FrozenThrough(), db.InsertMessageParams{TelegramMessageID: id, Body: "text", SentAt: now, IsTrigger: id != 2}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	sid, rid := uuid.New(), uuid.New()
	s.ProcessedThrough = 1
	s.Session = Snapshot{Target: config.TagTarget{Profile: "test"}, ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}
	if key, data := s.Status(); key != localize.Status || !data.Active || data.Profile != "test" {
		t.Fatal(key, data)
	}
	if key, err := s.Stop(ctx, q, false, now); err != nil || key != localize.Stopping {
		t.Fatal(key, err)
	}
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	s = load()
	if s.Cancel == nil || s.Cancel.Operation.RunID != rid || s.Session.Target.Profile != "test" {
		t.Fatal(s)
	}
	rows, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: s.ID, Through: 3})
	if err != nil || len(rows) != 2 || rows[0].Seq != 2 {
		t.Fatal(rows, err)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stop(ctx, db.New(savepoint), true, now); err != nil {
		t.Fatal(err)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	s = load()
	rows, err = q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: s.ID, Through: 3})
	if err != nil || len(rows) != 2 || s.Generation != 1 {
		t.Fatal(err, s.Generation, len(rows))
	}
	for range 2 {
		if key, err := s.Stop(ctx, q, true, now); err != nil || key != localize.NewDialog {
			t.Fatal(key, err)
		}
		if err := s.Save(ctx, q); err != nil {
			t.Fatal(err)
		}
		s = load()
	}
	if s.Generation != 3 || s.Cancel == nil || s.Cancel.Operation.RunID != rid || s.LastSeq != 0 || s.Session.ID != "" {
		t.Fatal(s)
	}
	rows, err = q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: s.ID, Through: 3})
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	s.Cancel = nil
	key := uuid.New()
	s.Submit = &Submission{Operation: orpheus.Operation{ExternalKey: "prior", Key: key, Body: []byte("private")}, Batch: conversation.Batch{Through: 2}}
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	s = load()
	prepared := s.Submit
	if _, err := s.Stop(ctx, q, true, now); err != nil || s.Cancel != nil {
		t.Fatal(err, s.Cancel)
	}
	s.Submit = prepared
	s.Submit.Started = true
	if s.FrozenThrough() != 2 {
		t.Fatal(s)
	}
	if _, err := s.Stop(ctx, q, true, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	s = load()
	if s.Submit != nil || s.Cancel == nil || s.Cancel.Operation.Key != key || len(s.Cancel.Operation.Body) > 0 || s.NextActionAt == nil {
		t.Fatal(s)
	}
}

func TestStopWithdrawsOpenAlbum(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"}); err != nil {
		t.Fatal(err)
	}
	d, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 9, ChatID: -1, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	s := State{Dialog: d}
	now := time.Now()
	for id := int64(1); id <= 2; id++ {
		if id == 2 {
			if _, err := s.Stop(ctx, q, false, now); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Record(ctx, q, &s.Dialog, 0, db.InsertMessageParams{TelegramMessageID: id, MediaGroupID: new("A"), IsTrigger: true, SentAt: now}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := q.NewMessages(ctx, db.NewMessagesParams{DialogID: d.ID, Through: s.LastSeq})
	if err != nil || len(rows) != 0 || s.NextActionAt != nil {
		t.Fatal(err, rows)
	}
}
