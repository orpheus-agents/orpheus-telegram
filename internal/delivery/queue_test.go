package delivery

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

type stub struct {
	calls int
	opts  telegram.SendOptions
	send  func(string, bool) (int64, error)
}

func (s *stub) Send(_ context.Context, _ config.Topic, text string, opts telegram.SendOptions) (int64, error) {
	s.opts = opts
	rich := opts.Rich
	s.calls++
	return s.send(text, rich)
}

func TestDelivery(t *testing.T) {
	ctx := t.Context()
	dsn := testdb.Schema(t)
	if err := migrations.Run(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	q := db.New(pool)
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
	stage := func(id uuid.UUID, text string, final bool) {
		t.Helper()
		if err := Stage(ctx, q, d, Source{Kind: "message", ID: id}, text, final, 55); err != nil {
			t.Fatal(err)
		}
	}
	due := func(n int) db.Delivery {
		t.Helper()
		p, err := q.DueParts(ctx, 10)
		if err != nil || len(p) != n {
			t.Fatal(len(p), err)
		}
		if n == 0 {
			return db.Delivery{}
		}
		return p[0]
	}
	metrics := telemetry.New()
	var client stub
	send := func(p db.Delivery) {
		t.Helper()
		if err := Dispatch(ctx, pool, &client, p, metrics); err != nil {
			t.Fatal(err)
		}
	}
	text := strings.Repeat("ё", 4096) + strings.Repeat("\n", 4096) + "🙂"
	id := uuid.New()
	stage(id, text, true)
	first := due(1)
	client.send = func(text string, rich bool) (int64, error) {
		if rich || len([]rune(text)) != 4096 {
			t.Error("wrong first part")
		}
		return 11, nil
	}
	send(first)
	send(first)
	stage(id, text, true)
	if client.opts.ReplyTo == nil || *client.opts.ReplyTo != 55 || client.calls != 1 {
		t.Fatal(client.calls)
	}
	second := due(1)
	if second.ReplyTo != nil || second.Part != 2 || second.Body != "🙂" {
		t.Fatal(second)
	}
	client.send = func(string, bool) (int64, error) { return 12, nil }
	send(second)
	due(0)
	stage(uuid.New(), "**bold**", true)
	client.send = func(_ string, rich bool) (int64, error) {
		if rich {
			return 0, &telegram.APIError{Code: 400, InvalidMarkup: true}
		}
		return 13, nil
	}
	send(due(1))
	send(due(1))
	if client.opts.ReplyTo == nil || *client.opts.ReplyTo != 55 {
		t.Fatal("lost reply on fallback")
	}
	stage(uuid.New(), "comment", false)
	send(due(1))
	if client.opts.ReplyTo != nil || !client.opts.Silent {
		t.Fatal("comment was not silent")
	}
	stage(uuid.New(), "wrong chat", true)
	client.send = func(string, bool) (int64, error) { return 0, telegram.ErrWrongDestination }
	send(due(1))
	due(0)
	if client.opts.Silent {
		t.Fatal("silent final")
	}
	rows, err := q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: d.ID, Through: 20})
	if err != nil || len(rows) != 3 || !rows[0].Outgoing || rows[0].Body != "**bold**" {
		t.Fatal(len(rows), err)
	}
	stage(uuid.New(), "unknown", false)
	client.send = func(string, bool) (int64, error) { return 0, errors.New("timeout") }
	for i := range 3 {
		p := due(1)
		if p.Attempts != i {
			t.Fatal(p.Attempts)
		}
		send(p)
		due(0)
		if _, err := pool.Exec(ctx, "UPDATE deliveries SET retry_at=now() WHERE retry_at IS NOT NULL"); err != nil {
			t.Fatal(err)
		}
	}
	due(0)
	rec := httptest.NewRecorder()
	metrics.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range []string{"delivery_errors_total 5", "delivery_retries_total 3", "undeliverable_total 2"} {
		if !strings.Contains(rec.Body.String(), "orpheus_telegram_"+line+"\n") {
			t.Fatal(line)
		}
	}
	stage(uuid.New(), "stale", true)
	client.send = func(string, bool) (int64, error) {
		_, err := pool.Exec(ctx, "UPDATE dialogs SET generation=generation+1")
		return 14, err
	}
	send(due(1))
	rows, err = q.RecentMessages(ctx, db.RecentMessagesParams{DialogID: d.ID, Through: 20})
	if err != nil || len(rows) != 3 {
		t.Fatal(len(rows), err)
	}
	for range 10 {
		stage(uuid.New(), "retired", true)
	}
	d.Generation++
	stage(uuid.New(), "current", true)
	part := due(1)
	if part.Body != "current" {
		t.Fatal(part)
	}
	worker, cancel := context.WithCancel(ctx)
	defer cancel()
	client.send = func(string, bool) (int64, error) { cancel(); return 15, nil }
	if err := Dispatch(worker, pool, &client, part, metrics); err != nil {
		t.Fatal(err)
	}
	due(0)
	row, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: d.ID, TelegramMessageID: 15})
	if err != nil || row.Body != "current" {
		t.Fatal(row, err)
	}
}

func TestRetry(t *testing.T) {
	p := db.Delivery{Attempts: 1}
	if delay, stop := retry(&p, &telegram.APIError{Code: 429, RetryAfter: 5 * time.Second}); stop || delay != 5*time.Second {
		t.Fatal(delay, stop)
	}
	if _, stop := retry(&p, &telegram.APIError{Code: 403}); !stop {
		t.Fatal("retried forbidden")
	}
}
