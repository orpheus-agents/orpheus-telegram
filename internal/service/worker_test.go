package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/dialog"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/testdb"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

type fakeBot struct {
	voice      bool
	transcript chan struct{}
	downloads  atomic.Int32
	reactions  chan int64
	sent       chan string
	started    chan struct{}
}

func (f *fakeBot) Poll(ctx context.Context, c telegram.Cursor) ([]telego.Update, telegram.Cursor, error) {
	if c.Offset != 0 {
		<-ctx.Done()
		return nil, c, ctx.Err()
	}
	m := &telego.Message{MessageID: 1, Date: time.Now().Unix(), Chat: telego.Chat{ID: 7, Type: telego.ChatTypePrivate}, From: &telego.User{ID: 7}, Text: "check logs"}
	if f.voice {
		m.Text = ""
		m.Voice = &telego.Voice{Duration: 3, FileSize: 4, FileID: "file"}
	}
	return []telego.Update{{UpdateID: 1, Message: m}}, telegram.Cursor{Offset: 2, LastUpdate: time.Now()}, nil
}
func (f *fakeBot) Download(_ context.Context, id string, size, limit int64) ([]byte, error) {
	f.downloads.Add(1)
	if id != "file" || size != 4 || limit != 100 {
		return nil, telegram.ErrUnavailable
	}
	return []byte("data"), nil
}
func (f *fakeBot) React(ctx context.Context, chatID, messageID int64) error {
	select {
	case f.reactions <- messageID:
	case <-ctx.Done():
	}
	<-ctx.Done()
	return ctx.Err()
}
func (f *fakeBot) Typing(context.Context, config.Topic) error {
	select {
	case f.started <- struct{}{}:
	default:
	}
	return nil
}
func (f *fakeBot) Send(ctx context.Context, t config.Topic, body string, opts telegram.SendOptions) (int64, error) {
	if opts.QuoteOffset > 0 {
		if opts.Silent && opts.ReplyTo != nil && *opts.ReplyTo == 1 && strings.Contains(body, "check logs") {
			f.transcript <- struct{}{}
			<-ctx.Done()
		}
		return 0, telegram.ErrUnavailable
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case f.sent <- fmt.Sprintf("%d:%t:%s", t.ChatID, opts.Rich, body):
	}
	if opts.Rich {
		return 13, nil
	}
	return 12, nil
}

func TestPollToAnswer(t *testing.T) {
	t.Run("text", func(t *testing.T) { pollToAnswer(t, false) })
	t.Run("voice", func(t *testing.T) { pollToAnswer(t, true) })
}
func pollToAnswer(t *testing.T, voice bool) {
	dsn := testdb.Schema(t)
	if err := migrations.Run(t.Context(), dsn, "up"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	t.Setenv("TELEGRAM_LANGUAGE", "en")
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	flow := config.Workflow{ID: "test", AllowedUserIDs: []int64{7}, DirectMessages: true, RequestReactions: true, SendCommentary: true, MaxConcurrentRuns: 1, InitialContextTokens: 2000, Profile: "dev", SandboxTemplate: "linux", Files: config.Files{Service: "telegram"}, HookTimeoutSeconds: 30, MaxSessionTokens: 1000}
	if voice {
		flow.Voice = config.Voice{Mode: "addressed", ShowTranscription: true, MaxDuration: time.Minute}
		flow.Files.MaxFileBytes = 100
	}
	p, err := dialog.NewPolicy(flow, 1<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	flows := []config.Workflow{flow}
	inbox, err := dialog.NewInbox(pool, telego.User{ID: 9, IsBot: true, Username: "OpsBot"}, flows, c)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := config.NewRoutes(9, flows)
	if err != nil {
		t.Fatal(err)
	}
	sid, rid := uuid.New(), uuid.New()
	started := make(chan struct{}, 1)
	progress := make(chan struct{})
	var submissions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/sessions" {
			submissions.Add(1)
			body, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || !strings.Contains(string(body), "check logs") || r.Header.Get("Idempotency-Key") == "" {
				t.Error("wrong admission")
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"session_id":"%s","run_id":"%s","message_id":"%s"}`, sid, rid, uuid.New())
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/events/stream") || r.URL.Query().Get("after") != "0" {
			t.Error("unexpected request", r.URL)
			return
		}
		select {
		case <-ctx.Done():
			t.Error("typing did not start")
			return
		case <-started:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// OpenCode can turn a comment into an answer under the same ID.
		messageID := uuid.New()
		for i, kind := range []string{"progress", "answer"} {
			if i == 1 {
				w.(http.Flusher).Flush()
				select {
				case <-progress:
				case <-ctx.Done():
					return
				}
			}
			_, _ = fmt.Fprintf(w, "id: %d\ndata: "+`{"session_id":"%s","id":"%d","type":"message.updated","data":{"id":"%s","session_id":"%s","run_id":"%s","role":"assistant","kind":"%s","text":"%s"}}`+"\n\n", i+1, sid, i+1, messageID, sid, rid, kind, kind)
		}
		_, _ = fmt.Fprintf(w, "id: 3\ndata: "+`{"session_id":"%s","id":"3","type":"run.updated","data":{"id":"%s","session_id":"%s","status":"completed"}}`+"\n\n", sid, rid, sid)
	}))
	defer srv.Close()
	core, err := orpheus.New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	x := &dialog.Executor{DB: pool, Core: core, Catalog: c, Routes: routes, Policies: map[string]dialog.Policy{"test": p}, Capacity: &dialog.Capacity{}}
	tg := &fakeBot{reactions: make(chan int64, 2), started: started, sent: make(chan string, 4)}
	var calls atomic.Int32
	if voice {
		tg.voice, tg.transcript = true, make(chan struct{}, 2)
		x.Telegram = tg
		x.Voice = &dialog.VoiceWorker{Router: inbox.Router(), Slots: make(chan struct{}, 4), Transcribe: func(ctx context.Context, data []byte, _ func(bool)) (string, error) {
			calls.Add(1)
			if string(data) != "data" {
				t.Error("wrong audio")
			}
			return "check logs" + strings.Repeat("x", 4500), nil
		}}
	}
	w := &workers{pool: pool, bots: map[int64]bot{9: {tg, inbox, x}}, wake: make(chan struct{}, 1)}
	done := make(chan error, 1)
	go func() { done <- w.run(ctx, ctx) }()
	defer func() { cancel(); <-done }()
	if voice {
		select {
		case <-tg.transcript:
			if submissions.Load() != 1 {
				t.Fatal("display before admission")
			}
		case <-ctx.Done():
			t.Fatal("missing transcript")
		}
	}
	for _, want := range []string{"7:false:progress", "7:true:answer"} {
		select {
		case <-ctx.Done():
			t.Fatal("missing", want)
		case got := <-tg.sent:
			if want == "7:false:progress" {
				close(progress)
			}
			if got != want {
				t.Fatal(got)
			}
		}
	}
	for {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE outgoing").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case id := <-tg.reactions:
		if id != 1 || len(tg.reactions) != 0 {
			t.Fatal(id)
		}
	case <-ctx.Done():
		t.Fatal("missing reaction")
	}
	if voice {
		if tg.downloads.Load() != 1 || calls.Load() != 1 {
			t.Fatal("duplicate voice processing")
		}
	}
	if submissions.Load() != 1 {
		t.Fatal(submissions.Load())
	}
}

func TestInterrupt(t *testing.T) {
	w := &workers{wake: make(chan struct{}, 1)}
	op, cancel := context.WithCancel(t.Context())
	defer cancel()
	send, abort := context.WithCancel(t.Context())
	defer abort()
	w.steps.Store(int64(9), cancel)
	w.sends.Store(int64(9), abort)
	w.interrupt(8, true)
	if op.Err() != nil || send.Err() != nil {
		t.Fatal("interrupted another dialog")
	}
	w.interrupt(9, false)
	if op.Err() == nil || send.Err() != nil {
		t.Fatal("stop should only stop agent work")
	}
	w.watch(t.Context(), op, dialog.State{ID: 9})
	if _, ok := w.streams.Load(int64(9)); ok {
		t.Fatal("started stream after interrupt")
	}
	w.interrupt(9, true)
	if send.Err() == nil {
		t.Fatal("reset left delivery in progress")
	}
}

type recoveryFile struct{}

func (recoveryFile) Download(context.Context, string, int64, int64) ([]byte, error) {
	return []byte("audio"), nil
}

func TestWatchDuringVoiceRecovery(t *testing.T) {
	w, _, rows := fixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watching, recognizing := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/events/stream") {
			t.Error("wrong request")
		}
		watching <- struct{}{}
		<-ctx.Done()
	}))
	defer server.Close()
	defer cancel()
	x := w.executor(9)
	var err error
	x.Core, err = orpheus.New(server.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	flow := config.Workflow{ID: "ops", DirectMessages: true, AllowedUserIDs: []int64{7, 8}, Voice: config.Voice{Mode: "addressed", MaxDuration: time.Minute}, Files: config.Files{MaxFileBytes: 100}}
	x.Policies = map[string]dialog.Policy{"ops": {Workflow: flow}}
	flows := []config.Workflow{flow}
	x.Routes, err = config.NewRoutes(9, flows)
	if err != nil {
		t.Fatal(err)
	}
	router, err := telegram.NewRouter(telego.User{ID: 9}, flows)
	if err != nil {
		t.Fatal(err)
	}
	x.Telegram = recoveryFile{}
	x.Voice = &dialog.VoiceWorker{Router: router, Slots: make(chan struct{}, 1), Transcribe: func(ctx context.Context, _ []byte, _ func(bool)) (string, error) {
		recognizing <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}}
	q := db.New(w.pool)
	s := dialog.State{Dialog: rows[0]}
	s.LastSeq = 1
	s.Session.ID = uuid.NewString()
	s.Session.Latest.ID, s.Session.Latest.Status = uuid.NewString(), "running"
	if err := s.Save(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := q.InsertMessage(ctx, db.InsertMessageParams{DialogID: s.ID, Seq: 1, Part: 1, TelegramMessageID: 1, AuthorID: new(int64(7)), SentAt: time.Now(), Tags: []string{}, PendingVoice: []byte(`{"FileID":"file","Seconds":10,"Addressed":true}`)}); err != nil {
		t.Fatal(err)
	}
	if err := dialog.Recover(ctx, w.pool, w.executor); err != nil {
		t.Fatal(err)
	}
	if err := w.schedule(ctx, ctx); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []chan struct{}{recognizing, watching} {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("stream blocked by recognition")
		}
	}
}
