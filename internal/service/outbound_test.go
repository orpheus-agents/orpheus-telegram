package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/conversation"
	"github.com/orpheus-agents/orpheus-telegram/internal/delivery"
	"github.com/orpheus-agents/orpheus-telegram/internal/dialog"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

type blockedBot struct {
	fakeBot
	entered  chan string
	release  chan struct{}
	attempts atomic.Int32
}

func (b *blockedBot) Send(ctx context.Context, topic config.Topic, text string, opts telegram.SendOptions) (int64, error) {
	select {
	case b.entered <- text:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if text == "slow" {
		select {
		case <-b.release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if text == "limit" && b.attempts.Add(1) == 1 {
		return 0, &telegram.APIError{Code: 429, RetryAfter: time.Second}
	}
	return 42, nil
}
func (b *blockedBot) expect(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-b.entered:
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing", want)
	}
}

func fixture(t *testing.T) (*workers, *blockedBot, []db.Dialog) {
	t.Helper()
	ctx := t.Context()
	dsn := testdb.Schema(t)
	if err := migrations.Run(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	q := db.New(pool)
	if err := q.EnsureBot(ctx, 9); err != nil {
		t.Fatal(err)
	}
	var rows []db.Dialog
	for _, chat := range []int64{7, 8} {
		a := db.EnsureDialogParams{BotID: 9, ChatID: chat, Workflow: "ops"}
		if err := q.EnsureDialog(ctx, a); err != nil {
			t.Fatal(err)
		}
		row, err := q.LockDialog(ctx, db.LockDialogParams(a))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	tg := &blockedBot{entered: make(chan string, 10), release: make(chan struct{})}
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	x := &dialog.Executor{DB: pool, Catalog: c, Capacity: &dialog.Capacity{}}
	w := &workers{pool: pool, bots: map[int64]bot{9: {client: tg, executor: x}}, wake: make(chan struct{}, 1)}
	t.Cleanup(w.group.Wait)
	return w, tg, rows
}

func stageCommand(t *testing.T, w *workers, chat int64, body string) {
	t.Helper()
	n, err := db.New(w.pool).QueueReply(t.Context(), db.QueueReplyParams{BotID: 9, ChatID: chat, Body: body, SenderID: 7})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func scheduleCommands(t *testing.T, ctx context.Context, w *workers) {
	t.Helper()
	if _, err := w.scheduleReplies(ctx, db.New(w.pool)); err != nil {
		t.Fatal(err)
	}
}

func TestSeparateSendSlots(t *testing.T) {
	w, tg, rows := fixture(t)
	ctx := t.Context()
	q := db.New(w.pool)
	stage := func(row db.Dialog, text string) {
		if err := delivery.Stage(ctx, q, row, delivery.Source{Kind: "message", ID: uuid.New()}, text, false, 0); err != nil {
			t.Fatal(err)
		}
	}
	schedule := func() {
		if err := w.scheduleSends(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	stage(rows[0], "slow")
	schedule()
	tg.expect(t, "slow")
	for range 64 {
		stage(rows[0], "more")
	}
	stage(rows[1], "other")
	stageCommand(t, w, 7, "limit")
	schedule()
	tg.expect(t, "other")
	close(tg.release)
	w.group.Wait()
	start := time.Now()
	scheduleCommands(t, ctx, w)
	tg.expect(t, "limit")
	w.group.Wait()
	// The retry delay survives a new scheduler.
	restarted := &workers{pool: w.pool, bots: w.bots}
	scheduleCommands(t, ctx, restarted)
	restarted.group.Wait()
	if tg.attempts.Load() != 1 {
		t.Fatal("retried early")
	}
	time.Sleep(time.Second)
	scheduleCommands(t, ctx, restarted)
	restarted.group.Wait()
	tg.expect(t, "limit")
	if time.Since(start) < time.Second {
		t.Fatal("ignored retry_after")
	}
}

type burstBot struct{ *blockedBot }

func (b burstBot) Poll(ctx context.Context, c telegram.Cursor) ([]telego.Update, telegram.Cursor, error) {
	first, n, chat, cmd := int(c.Offset), 100, int64(7), "/id"
	switch first {
	case 0:
		first = 1
	case 101:
	case 201:
		n, chat, cmd = 1, 8, "/new"
	default:
		<-ctx.Done()
		return nil, c, ctx.Err()
	}
	var page []telego.Update
	for id := first; id < first+n; id++ {
		page = append(page, telego.Update{UpdateID: id, Message: &telego.Message{MessageID: id, Date: time.Now().Unix(), Chat: telego.Chat{ID: chat, Type: "private"}, From: &telego.User{ID: chat}, Text: cmd, Entities: []telego.MessageEntity{{Type: "bot_command", Length: len(cmd)}}}})
	}
	return page, telegram.Cursor{Offset: int64(first + n), LastUpdate: time.Now()}, nil
}

func TestBacklogDoesNotBlockReset(t *testing.T) {
	w, tg, rows := fixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b := w.bots[9]
	b.client = burstBot{tg}
	var err error
	b.inbox, err = dialog.NewInbox(w.pool, telego.User{ID: 9, Username: "OpsBot"}, []config.Workflow{{ID: "ops", DirectMessages: true, AllowedUserIDs: []int64{8}}}, b.executor.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	reset := make(chan int64, 1)
	b.inbox.OnStop = func(id int64, cleared bool) {
		if cleared {
			reset <- id
		}
	}
	stageCommand(t, w, 7, "slow")
	scheduleCommands(t, ctx, w)
	tg.expect(t, "slow")
	w.group.Go(func() { _ = w.poll(ctx, 9, b) })
	select {
	case id := <-reset:
		if id != rows[1].ID {
			t.Fatal(id)
		}
	case <-ctx.Done():
		t.Fatal("control blocked")
	}
}

func TestMissingSessionOnStream(t *testing.T) {
	w, _, rows := fixture(t)
	ctx := t.Context()
	x := w.bots[9].executor
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"error":{"code":"session_not_found"}}`)
	}))
	defer srv.Close()
	var err error
	x.Core, err = orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	q := db.New(w.pool)
	s := dialog.State{Dialog: rows[0], Session: dialog.Snapshot{ID: uuid.NewString(), Latest: conversation.Run{ID: uuid.NewString(), Status: "running"}}}
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	stale := s
	stale.Generation++
	if err := x.SessionMissing(ctx, stale); err != nil {
		t.Fatal(err)
	}
	before, err := x.Step(ctx, s.ID)
	if err != nil || !before.Active() {
		t.Fatal("stale watcher retired run", err)
	}
	w.watch(ctx, ctx, s)
	w.group.Wait()
	got, err := x.Step(ctx, s.ID)
	if err != nil || got.Active() || got.Session.SandboxState != "unavailable" {
		t.Fatal(got.Session, err)
	}
}

type refusedBot struct {
	*blockedBot
	code    int
	started chan struct{}
	stopped chan error
}

func (b refusedBot) Poll(ctx context.Context, c telegram.Cursor) ([]telego.Update, telegram.Cursor, error) {
	if b.code == 0 {
		close(b.started)
		<-ctx.Done()
		b.stopped <- ctx.Err()
		return nil, c, ctx.Err()
	}
	select {
	case <-b.started:
	case <-ctx.Done():
		return nil, c, ctx.Err()
	}
	b.attempts.Add(1)
	return nil, c, &telegram.APIError{Code: b.code}
}
func TestPollingRefused(t *testing.T) {
	for _, code := range []int{401, 403, 409} {
		w, tg, _ := fixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		b := w.bots[9]
		started, stopped := make(chan struct{}), make(chan error, 1)
		b.client = refusedBot{tg, code, started, stopped}
		peer := b
		peer.client = refusedBot{tg, 0, started, stopped}
		inbox, e := dialog.NewInbox(w.pool, telego.User{ID: 10, Username: "OtherBot"}, nil, b.executor.Catalog)
		if e != nil {
			cancel()
			t.Fatal(e)
		}
		peer.inbox = inbox
		w.bots[10] = peer
		var err error
		b.inbox, err = dialog.NewInbox(w.pool, telego.User{ID: 9, Username: "OpsBot"}, nil, b.executor.Catalog)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		w.bots[9] = b
		err = w.run(ctx, ctx)
		beforeDeadline := ctx.Err() == nil
		cancel()
		select {
		case stoppedErr := <-stopped:
			if !beforeDeadline || !errors.Is(stoppedErr, context.Canceled) {
				t.Fatal(stoppedErr)
			}
		default:
			t.Fatal("peer poller did not stop")
		}
		if e, ok := errors.AsType[*telegram.APIError](err); !ok || e.Code != code {
			t.Fatal(code, err)
		}
		want := int32(1)
		if code == 409 {
			want = 2
		}
		if attempts := tg.attempts.Load(); attempts != want {
			t.Fatalf("code %d: got %d attempts, want %d", code, attempts, want)
		}
	}
}

func TestDropMigratedCommands(t *testing.T) {
	w, tg, _ := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stageCommand(t, w, -1, "slow")
	stageCommand(t, w, -1, "slow")
	scheduleCommands(t, ctx, w)
	tg.expect(t, "slow")
	stageCommand(t, w, -2, "other")
	q := db.New(w.pool)
	if err := q.ClearReplies(ctx, db.ClearRepliesParams{BotID: 9, ChatID: -1}); err != nil {
		t.Fatal(err)
	}
	w.outbound.drop(9, -1)
	scheduleCommands(t, ctx, w)
	tg.expect(t, "other")
	done := make(chan struct{})
	go func() { w.group.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("command send still in flight")
	}
	if rows, err := q.ReplyHeads(ctx); err != nil || len(rows) != 0 {
		t.Fatal("stale commands")
	}
}

func TestPublicReplySurvivesRestart(t *testing.T) {
	w, tg, _ := fixture(t)
	ctx := t.Context()
	in, err := dialog.NewInbox(w.pool, telego.User{ID: 9, Username: "OpsBot"}, nil, w.bots[9].executor.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	page := []telego.Update{{UpdateID: 1, Message: &telego.Message{
		MessageID: 1, Chat: telego.Chat{ID: 42, Type: "private"}, From: &telego.User{ID: 42}, Text: "/id",
		Entities: []telego.MessageEntity{{Type: "bot_command", Length: 3}},
	}}}
	cursor := telegram.Cursor{Offset: 2, LastUpdate: time.Now()}
	for range 2 {
		if err := in.Accept(ctx, page, cursor); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := w.pool.QueryRow(ctx, "SELECT count(*) FROM dialogs WHERE chat_id=42").Scan(&count); err != nil || count != 0 {
		t.Fatal("public dialog", count, err)
	}
	stageCommand(t, w, 42, "second")
	q := db.New(w.pool)
	heads, err := q.ReplyHeads(ctx)
	if err != nil || len(heads) != 1 {
		t.Fatal(heads, err)
	}
	// Simulate process death after the first claim, before a receipt.
	if _, err := q.AttemptReply(ctx, db.AttemptReplyParams{ID: heads[0].ID}); err != nil {
		t.Fatal(err)
	}
	restarted := &workers{pool: w.pool, bots: w.bots}
	scheduleCommands(t, ctx, restarted)
	restarted.group.Wait()
	if len(tg.entered) > 0 {
		t.Fatal("sent before the attempt lease expired")
	}
	if _, err := w.pool.Exec(ctx, "UPDATE command_replies SET retry_at=now() WHERE id=$1", heads[0].ID); err != nil {
		t.Fatal(err)
	}
	want, err := w.bots[9].executor.Catalog.Text(localize.ID, localize.Data{UserID: 42, ChatID: 42})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{want, "second"} {
		scheduleCommands(t, ctx, restarted)
		restarted.group.Wait()
		tg.expect(t, text)
	}
	if heads, err := q.ReplyHeads(ctx); err != nil || len(heads) != 0 {
		t.Fatal(heads, err)
	}
}

func TestReplyCapacityAndRevocation(t *testing.T) {
	w, tg, _ := fixture(t)
	ctx := t.Context()
	q := db.New(w.pool)
	for i := range 128 {
		stageCommand(t, w, int64(i+1), "ok")
	}
	for range 127 {
		stageCommand(t, w, 1, "ok")
	}
	for _, chat := range []int64{1, 129} {
		n, err := q.QueueReply(ctx, db.QueueReplyParams{BotID: 9, ChatID: chat, Body: "overflow"})
		if err != nil || n != 0 {
			t.Fatal(chat, n, err)
		}
	}
	if err := q.DiscardOrphanReplies(ctx, []int64{10}); err != nil {
		t.Fatal(err)
	}
	routes, err := config.NewRoutes(9, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.bots[9].executor.Routes = routes
	n, err := q.QueueReply(ctx, db.QueueReplyParams{BotID: 9, ChatID: 8, SenderID: 8, Workflow: "gone", Body: "private status"})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	scheduleCommands(t, ctx, w)
	w.group.Wait()
	if heads, err := q.ReplyHeads(ctx); err != nil || len(heads) != 0 || len(tg.entered) > 0 {
		t.Fatal(heads, err)
	}
}

type wrongReply struct{ *blockedBot }

func (b wrongReply) Send(context.Context, config.Topic, string, telegram.SendOptions) (int64, error) {
	b.attempts.Add(1)
	return 0, telegram.ErrWrongDestination
}

func TestNoRetryAfterWrongCommandDestination(t *testing.T) {
	w, tg, _ := fixture(t)
	b := w.bots[9]
	b.client = wrongReply{tg}
	w.bots[9] = b
	stageCommand(t, w, 7, "wrong")
	stageCommand(t, w, 8, "exhausted")
	ctx := t.Context()
	if _, err := w.pool.Exec(ctx, "UPDATE command_replies SET attempts=3 WHERE chat_id=8"); err != nil {
		t.Fatal(err)
	}
	scheduleCommands(t, ctx, w)
	w.group.Wait()
	if heads, err := db.New(w.pool).ReplyHeads(ctx); err != nil || len(heads) != 0 || tg.attempts.Load() != 1 {
		t.Fatal(heads, err, tg.attempts.Load())
	}
}

type shutdownBot struct {
	*blockedBot
	stop context.CancelFunc
	code int
}

func (b shutdownBot) Send(context.Context, config.Topic, string, telegram.SendOptions) (int64, error) {
	b.stop()
	return 0, &telegram.APIError{Code: b.code, RetryAfter: 120 * time.Second}
}

func TestCommandResultDuringShutdown(t *testing.T) {
	w, tg, _ := fixture(t)
	q := db.New(w.pool)
	ctx := t.Context()
	for _, code := range []int{403, 429} {
		stageCommand(t, w, 7, "reply")
		send, cancel := context.WithCancel(ctx)
		b := w.bots[9]
		b.client = shutdownBot{tg, cancel, code}
		w.bots[9] = b
		scheduleCommands(t, send, w)
		w.group.Wait()
		cancel()
		rows, err := q.ReplyHeads(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if code == 403 {
			if len(rows) != 0 {
				t.Fatal("permanent failure still queued")
			}
			continue
		}
		var delayed bool
		if err := w.pool.QueryRow(ctx, "SELECT retry_at > now() + interval '110 seconds' FROM command_replies WHERE attempts=1").Scan(&delayed); err != nil || !delayed {
			t.Fatal("lost retry_after", err)
		}
	}
}

func TestStaleCommandResult(t *testing.T) {
	w, _, _ := fixture(t)
	ctx := t.Context()
	stageCommand(t, w, 7, "reply")
	q := db.New(w.pool)
	heads, err := q.ReplyHeads(ctx)
	if err != nil || len(heads) != 1 {
		t.Fatal(heads, err)
	}
	id := heads[0].ID
	if _, err := q.AttemptReply(ctx, db.AttemptReplyParams{ID: id}); err != nil {
		t.Fatal(err)
	}
	second := db.AttemptReplyParams{ID: id, Attempts: 1}
	if _, err := q.AttemptReply(ctx, second); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("overlapping lease", err)
	}
	if _, err := w.pool.Exec(ctx, "UPDATE command_replies SET retry_at=now() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := q.AttemptReply(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := q.DelayReply(ctx, db.DelayReplyParams{ID: id, Attempts: 1, DelaySeconds: 0}); err != nil {
		t.Fatal(err)
	}
	if err := q.DeleteReply(ctx, db.DeleteReplyParams{ID: id, Attempts: 1}); err != nil {
		t.Fatal(err)
	}
	heads, err = q.ReplyHeads(ctx)
	if err != nil || len(heads) != 1 || heads[0].Due || heads[0].Attempts != 2 {
		t.Fatal(heads, err)
	}
}

func TestRevokedDelayedCommandDoesNotBlockAnswer(t *testing.T) {
	w, tg, rows := fixture(t)
	ctx := t.Context()
	q := db.New(w.pool)
	routes, err := config.NewRoutes(9, []config.Workflow{{ID: "ops", DirectMessages: true, AllowedUserIDs: []int64{8}}})
	if err != nil {
		t.Fatal(err)
	}
	w.bots[9].executor.Routes = routes
	if _, err := q.QueueReply(ctx, db.QueueReplyParams{BotID: 9, ChatID: 8, SenderID: 8, Workflow: "previous", Body: "old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, "UPDATE command_replies SET retry_at=now()+interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	if err := delivery.Stage(ctx, q, rows[1], delivery.Source{Kind: "message", ID: uuid.New()}, "answer", false, 0); err != nil {
		t.Fatal(err)
	}
	if err := w.scheduleSends(ctx, q); err != nil {
		t.Fatal(err)
	}
	w.group.Wait()
	tg.expect(t, "answer")
	if heads, err := q.ReplyHeads(ctx); err != nil || len(heads) != 0 {
		t.Fatal(heads, err)
	}
}

func TestStopSnapshotBeforeStreamExit(t *testing.T) {
	for _, first := range []string{"poll", "poll-before-older-terminal", "stream"} {
		t.Run(first, func(t *testing.T) {
			w, _, rows := fixture(t)
			ctx := t.Context()
			x := w.bots[9].executor
			q := db.New(w.pool)
			sid, rid, mid := uuid.New(), uuid.New(), uuid.New()
			result := fmt.Sprintf(`{"id":"%s","session_id":"%s","status":"cancelled","stop_reason":"user_request","usage":{"total_tokens":42},"final_message":{"id":"%s","text":"done"}}`, rid, sid, mid)
			srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/cancel"):
					_, _ = fmt.Fprintf(out, `{"run_id":"%s","status":"cancelled"}`, rid)
				case strings.HasSuffix(r.URL.Path, "/events/stream"):
					out.Header().Set("Content-Type", "text/event-stream")
					previous := fmt.Sprintf(`{"id":"%s","session_id":"%s","status":"cancelling"}`, rid, sid)
					if first == "poll-before-older-terminal" {
						previous = strings.Replace(result, `"total_tokens":42`, `"total_tokens":20`, 1)
					}
					for i, body := range []string{previous, result} {
						_, _ = fmt.Fprintf(out, "id: %d\ndata: {\"id\":\"%d\",\"session_id\":\"%s\",\"type\":\"run.updated\",\"data\":%s}\n\n", i+1, i+1, sid, body)
					}
				default:
					_, _ = io.WriteString(out, result)
				}
			}))
			defer srv.Close()
			var err error
			x.Core, err = orpheus.New(srv.URL, "test")
			if err != nil {
				t.Fatal(err)
			}
			s := dialog.State{Dialog: rows[0], Session: dialog.Snapshot{ID: sid.String(), Latest: conversation.Run{ID: rid.String(), Status: "running"}}}
			key, err := s.Stop(ctx, q, false, time.Now())
			if err != nil || key != localize.Stopping {
				t.Fatal(key, err)
			}
			if err := s.Save(ctx, q); err != nil {
				t.Fatal(err)
			}
			pending, err := x.Step(ctx, s.ID)
			if err != nil || !pending.Active() || pending.Cancel == nil {
				t.Fatal(pending, err)
			}
			if first != "stream" {
				if _, err := x.Step(ctx, s.ID); err != nil {
					t.Fatal(err)
				}
			}
			w.watch(ctx, ctx, s)
			w.group.Wait()
			row, err := q.LockDialogByID(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := dialog.Load(row)
			if err != nil || got.Active() || got.Cancel != nil || got.Session.TotalTokens != 42 || got.Session.RunTokens != 42 || !got.Session.Answered {
				t.Fatal(got.Session, err)
			}
			parts, err := q.DueParts(ctx, 10)
			if err != nil || len(parts) != 1 || !parts[0].IsFinal || parts[0].Body != "done" {
				t.Fatal(parts, err)
			}
		})
	}
}

type transcriptBot struct{ *blockedBot }

func (b transcriptBot) Send(ctx context.Context, _ config.Topic, text string, opts telegram.SendOptions) (int64, error) {
	if !opts.Silent || opts.ReplyTo == nil || *opts.ReplyTo != 1 || opts.QuoteOffset == 0 {
		return 0, errors.New("bad options")
	}
	b.entered <- text
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-b.release:
		return 0, errors.New("missing original")
	}
}

func TestInterruptTranscript(t *testing.T) {
	for _, mode := range []string{"reset", "failure", "stale"} {
		w, tg, rows := fixture(t)
		b := w.bots[9]
		b.client = transcriptBot{tg}
		s := dialog.State{Dialog: rows[0], Display: []dialog.Transcript{{ID: 1, Seconds: 5, Text: strings.Repeat("x", 9100)}}}
		if mode == "stale" {
			s.Generation++
			close(tg.release)
		}
		done := make(chan struct{})
		w.group.Go(func() { defer close(done); w.display(t.Context(), b, s) })
		if mode != "stale" {
			select {
			case <-tg.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("no transcript")
			}
			if mode == "reset" {
				w.interrupt(s.ID, true)
			} else {
				close(tg.release)
			}
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("blocked transcript", mode)
		}
		if len(tg.entered) > 0 {
			t.Fatal("unexpected part", mode)
		}
	}
}
