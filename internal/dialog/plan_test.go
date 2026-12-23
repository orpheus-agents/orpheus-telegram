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
	if err := json.Unmarshal(s.Submit.Operation.Body, &req); err != nil || len(req.Messages) != 2 ||
		!strings.HasPrefix(req.Messages[0].Text, "---\nrole: discussion\n") ||
		!strings.HasSuffix(req.Messages[1].Text, "\n---\nfirst") {
		t.Fatal(err)
	}
	s.Session = Snapshot{ID: uuid.NewString(), Revision: p.Revision, AllowMultipleRuns: true, MaxTokens: 1000, Latest: conversation.Run{Status: "completed"}, Target: s.Submit.Target}
	s.Submit = nil
	s.ProcessedThrough = 2
	if _, err := s.Plan(ctx, q, p, now); err != nil || s.Submit == nil || s.Submit.From != 3 || s.Submit.Operation.SessionID == uuid.Nil || s.Submit.Operation.Namespace != "" {
		t.Fatal(err)
	}
	s.Session.SandboxState = "deleted"
	s.Submit = nil
	if _, err := s.Plan(ctx, q, p, now); err != nil || s.Submit == nil || s.Submit.From != 1 || s.Submit.Operation.SessionID != uuid.Nil || s.Submit.Operation.Namespace != "telegram/ops" {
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
	if m.Messages[0].ExternalKey == nil || *m.Messages[0].ExternalKey != sub.Operation.Key.String() ||
		!strings.HasPrefix(m.Messages[0].Text, "---\nmessages:\n") || !strings.Contains(m.Messages[0].Text, "> passive") {
		t.Fatal(m.Messages)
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

	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, m := range []db.InsertMessageParams{
		{TelegramMessageID: 5, MediaGroupID: new("A"), SentAt: now},
		{TelegramMessageID: 6, IsTrigger: true, Body: "look at the photos", SentAt: now},
	} {
		if err := store.Record(ctx, q, &s.Dialog, s.ProcessedThrough, m, false, now); err != nil {
			t.Fatal(err)
		}
	}

	p := testPolicy(t)
	b, err := s.Plan(ctx, q, p, now)
	if err != nil || b.Through != 6 || s.Submit != nil || s.NextActionAt == nil || !s.NextActionAt.Equal(now.Add(time.Second)) {
		t.Fatal(b, err)
	}
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	if ids, err := q.DueDialogs(ctx, 1); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
	if _, err := s.Plan(ctx, q, p, now.Add(time.Second)); err != nil || s.Submit == nil {
		t.Fatal(err)
	}
}

func TestPolicyEnvelope(t *testing.T) {
	p := testPolicy(t)
	if _, err := NewPolicy(p.Workflow, 4096, false); err == nil {
		t.Fatal("hook cannot fit")
	}
	p.Workflow.Instructions = strings.Repeat("x", 1<<20)
	if _, err := NewPolicy(p.Workflow, 1<<20, false); err == nil {
		t.Fatal("instructions cannot fit")
	}
}

func TestPlanExcludesHiddenAlbumParts(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	q := db.New(pool)
	p := testPolicy(t)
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
	_, err = pool.Exec(ctx, `INSERT INTO messages(dialog_id,seq,part,telegram_message_id,sent_at,body,media_group_id,excluded,is_trigger) VALUES
 ($1,1,1,1,now(),'hidden','A',true,false),
 ($1,1,2,2,now(),'visible','A',false,false),
 ($1,2,1,3,now(),'request',null,false,true)`, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	s := State{Dialog: row}
	s.LastSeq = 2
	if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil {
		t.Fatal(err)
	}
	body := string(s.Submit.Operation.Body)
	if strings.Contains(body, "hidden") || !strings.Contains(body, "visible") || s.Submit.MaxTokens != 10000 {
		t.Fatal("unexpected context or limit")
	}
	s.Submit = nil
	p.MaxBytes = 1
	if b, err := s.Plan(ctx, q, p, time.Now()); !errors.Is(err, conversation.ErrOversize) || b.First != 2 || b.Through != 2 {
		t.Fatal(b, err)
	}
}

func TestRecheckStoredBotContext(t *testing.T) {
	p := testPolicy(t)
	p.Workflow.ContextBotIDs = []int64{5}
	rows := []db.Message{
		{Seq: 1, Part: 1, IsBot: true, AuthorID: new(int64(4)), Body: "revoked", Attachments: []byte("invalid")},
		{Seq: 2, Part: 1, IsBot: true, AuthorID: new(int64(5)), Body: "allowed"},
		{Seq: 3, Part: 1, IsBot: true, Outgoing: true, Body: "previous answer"},
		{Seq: 4, Part: 1, IsTrigger: true, Body: "request", ReplyContext: []byte(`{"bot_id":4,"text":"revoked"}`)},
	}
	s := State{BotID: 9}
	sub, err := s.prepare(p, conversation.CreateSession, rows, conversation.Batch{First: 4, Through: 4})
	if err != nil {
		t.Fatal(err)
	}
	body := string(sub.Operation.Body)
	if strings.Contains(body, "revoked") || !strings.Contains(body, "allowed") || !strings.Contains(body, "previous answer") {
		t.Fatal(body)
	}
}

func TestQuoteCannotRejectRequest(t *testing.T) {
	s := State{BotID: 9}
	b := conversation.Batch{First: 1, Through: 1}
	rows := []db.Message{{Seq: 1, Part: 1, TelegramMessageID: 3, IsTrigger: true, Body: "question"}}
	p := testPolicy(t)
	plain, err := s.prepare(p, conversation.CreateSession, rows, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, tokens := range []bool{true, false} {
		p = testPolicy(t)
		if tokens {
			p.Workflow.InitialContextTokens = 128
		} else {
			p.MaxBytes = len(plain.Operation.Body) + 16
		}
		rows[0].ReplyContext = []byte(`{"text":"` + strings.Repeat("x", 500) + `"}`)
		sub, err := s.prepare(p, conversation.CreateSession, rows, b)
		if err != nil || !strings.Contains(string(sub.Operation.Body), "question") || strings.Contains(string(sub.Operation.Body), "reply_context") {
			t.Fatal(tokens, err)
		}
	}
}

func TestBotDowngradeKeepsAlbum(t *testing.T) {
	ctx := t.Context()
	pool := database(t)
	q, s, _ := queuedPool(t, pool)
	p := testPolicy(t)
	p.Workflow.ContextBotIDs = []int64{6}
	p.allowed = func(m db.Message) bool { return !m.IsBot }
	_, err := pool.Exec(ctx, `UPDATE messages SET body='bot part',author_id=6,is_bot=true,tags='{fast}',media_group_id='A' WHERE seq=1;
 INSERT INTO messages(dialog_id,seq,part,telegram_message_id,sent_at,author_id,is_bot,body,media_group_id,is_trigger,tags)
 SELECT dialog_id,1,2,17,now(),6,true,'second part','A',true,'{fast}' FROM messages WHERE seq=1`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil || s.Submit.Batch.First != 3 {
		t.Fatal(err)
	}
	body := string(s.Submit.Operation.Body)
	if !strings.Contains(body, "bot part") || !strings.Contains(body, "second part") {
		t.Fatal("lost context")
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE seq=1 AND NOT is_trigger AND NOT excluded AND cardinality(tags)=0").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestWorkflowNamespaceSurvivesRestartAndReset(t *testing.T) {
	ctx := t.Context()
	p := testPolicy(t)
	q, s, _ := queued(t)
	restart := func() {
		t.Helper()
		if err := s.Save(ctx, q); err != nil {
			t.Fatal(err)
		}
		row, err := q.LockDialogByID(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		s, err = Load(row)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil {
		t.Fatal(err)
	}
	s.Submit.Started = true
	restart()
	a := api.Accepted{SessionID: uuid.New(), RunID: uuid.New(), MessageID: uuid.New()}
	if err := s.Accepted(ctx, q, s.Submit.Operation.Key, a); err != nil {
		t.Fatal(err)
	}
	s.Session.Latest.Status = "completed"
	restart()
	if _, err := s.Plan(ctx, q, p, time.Now()); err != nil || s.Submit == nil || s.Submit.Operation.SessionID != a.SessionID {
		t.Fatal("expected a continuation", err)
	}
	s.Submit.Started = true
	key := s.Submit.Operation.Key
	if _, err := s.Stop(ctx, q, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	restart()
	if s.Cancel == nil || s.Cancel.Operation.Namespace != "telegram/ops" || s.Cancel.Operation.Key != key || len(s.Cancel.Operation.Body) != 0 {
		t.Fatal("lost address of the unconfirmed run")
	}
}
