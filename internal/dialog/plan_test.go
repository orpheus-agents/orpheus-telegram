package dialog

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"

	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	api "github.com/orpheus-agents/orpheus/client"
)

func testPolicy(t *testing.T) Policy {
	t.Helper()
	w := config.Workflow{ID: "ops", AllowedChatIDs: []int64{-1}, AllowedUserIDs: []int64{7}, InitialContextTokens: 1000, Profile: "default", SandboxTemplate: "linux", Files: config.Files{Service: "telegram", MaxFileBytes: 100, MaxBatchBytes: 1000}, HookTimeoutSeconds: 30, MaxSessionTokens: 10000}
	p, err := NewPolicy(w, 1<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlan(t *testing.T) {
	pool := database(t)
	p := testPolicy(t)
	ctx := t.Context()
	now := time.Now()
	q := db.New(pool)
	if err := q.EnsureBot(ctx, 99); err != nil {
		t.Fatal(err)
	}
	if err := q.EnsureDialog(ctx, db.EnsureDialogParams{BotID: 99, ChatID: -1, Workflow: "ops"}); err != nil {
		t.Fatal(err)
	}
	row, err := q.LockDialog(ctx, db.LockDialogParams{BotID: 99, ChatID: -1, Workflow: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{"discussion", "first", "later"} {
		if err := store.Record(ctx, q, &row, 0, db.InsertMessageParams{TelegramMessageID: int64(i + 1), Body: body, SentAt: now, IsTrigger: i > 0}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Load(row)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, q, p, now); err != nil || s.Submit == nil || s.Submit.Batch.Through != 2 {
		t.Fatal(err)
	}
	var req api.CreateSession
	if err := json.Unmarshal(s.Submit.Operation.Body, &req); err != nil || len(req.Messages) != 2 || !strings.Contains(req.Messages[1].Text, "first") {
		t.Fatal(err)
	}
	s.Session = Snapshot{ID: uuid.NewString(), Revision: p.Revision, AllowMultipleRuns: true, MaxTokens: 1000, Latest: conversation.Run{Status: "completed"}, Target: s.Submit.Target}
	s.Submit = nil
	s.ProcessedThrough = 2
	if _, err := s.Plan(ctx, q, p, now); err != nil || s.Submit == nil || s.Submit.From != 3 || s.Submit.Operation.SessionID == uuid.Nil {
		t.Fatal(err)
	}
	s.Session.SandboxState = "deleted"
	s.Submit = nil
	if _, err := s.Plan(ctx, q, p, now); err != nil || s.Submit == nil || s.Submit.From != 1 || s.Submit.Operation.SessionID != uuid.Nil {
		t.Fatal(err)
	}
}

func TestClarificationImport(t *testing.T) {
	p := testPolicy(t)
	s := State{Session: Snapshot{Session: conversation.Session{ID: uuid.NewString(), Latest: conversation.Run{ID: uuid.NewString()}}}}
	b := conversation.Batch{First: 2, Through: 2}
	rows := []db.Message{{Seq: 1, Part: 1, Body: "passive"}, {Seq: 2, Part: 1, TelegramMessageID: 12, IsTrigger: true, Attachments: []byte(`{"file_id":"f","name":"report.pdf","size":10,"kind":"document"}`)}}
	if sub, err := s.prepare(p, conversation.Clarify, rows, b); err != nil || sub != nil {
		t.Fatal(err)
	}
	p.CanImport = true
	sub, err := s.prepare(p, conversation.Clarify, rows, b)
	if err != nil || sub == nil || sub.Import == nil || len(sub.Import.Files) != 1 {
		t.Fatal(err)
	}
	var m api.SendMessage
	if err := json.Unmarshal(sub.Operation.Body, &m); err != nil || len(m.Messages) != 1 || !strings.Contains(m.Messages[0].Text, sub.Import.Reference(12)) {
		t.Fatal(err)
	}
	p.MaxBytes = 1
	if _, err := s.prepare(p, conversation.Clarify, rows, b); !errors.Is(err, conversation.ErrOversize) {
		t.Fatal(err)
	}
}

func TestPlanWaitsForPassiveAlbum(t *testing.T) {
	q, s, _ := queued(t)
	ctx := t.Context()
	s.ProcessedThrough = 4
	s.NextActionAt = nil
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, m := range []db.InsertMessageParams{
		{TelegramMessageID: 5, MediaGroupID: new("A"), SentAt: now},
		{TelegramMessageID: 6, IsTrigger: true, Body: "look at the photos", SentAt: now},
	} {
		if err := store.Record(ctx, q, &s.Dialog, s.ProcessedThrough, m, false, now); err != nil {
			t.Fatal(err)
		}
	}
	s.NextActionAt = nil
	p := testPolicy(t)
	b, err := s.Plan(ctx, q, p, now)
	if err != nil || b.Through != 6 || s.Submit != nil || s.NextActionAt == nil || !s.NextActionAt.Equal(now.Add(time.Second)) {
		t.Fatal(b, err)
	}
	if _, err := s.Plan(ctx, q, p, now.Add(time.Second)); err != nil || s.Submit == nil {
		t.Fatal(err)
	}
}

func TestPlanExcludesHiddenAlbumParts(t *testing.T) {
	p := testPolicy(t)
	rows := []db.Message{
		{Seq: 1, Part: 1, Excluded: true, Body: "hidden"},
		{Seq: 1, Part: 2, Body: "visible", TelegramMessageID: 2, MediaGroupID: new("A")},
		{Seq: 2, Part: 1, IsTrigger: true, Body: "request", TelegramMessageID: 3},
	}
	sub, err := (State{BotID: 9}).prepare(p, conversation.CreateSession, rows, conversation.Batch{First: 2, Through: 2})
	if err != nil || sub == nil {
		t.Fatal(err)
	}
	body := string(sub.Operation.Body)
	if strings.Contains(body, "hidden") || !strings.Contains(body, "visible") {
		t.Fatal("unexpected context")
	}
}
