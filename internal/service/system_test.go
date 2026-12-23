package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/dialog"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

func TestSystemEndpoints(t *testing.T) {
	sys := &system{metrics: telemetry.New()}
	h := sys.handler()
	for _, ready := range []bool{false, true, false} {
		if ready {
			sys.running.Store(&workerState{ctx: t.Context()})
		} else {
			sys.running.Store(nil)
		}
		for path, want := range map[string]int{"/healthz": 200, "/health": 200, "/readyz": 200, "/ready": 200, "/metrics": 200, "/": 404} {
			if !ready && strings.HasPrefix(path, "/ready") {
				want = 503
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
			if rec.Code != want {
				t.Fatal(path, rec.Code)
			}
			if path == "/metrics" && !strings.Contains(rec.Body.String(), "go_goroutines") {
				t.Fatal("missing process metrics")
			}
		}
	}
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if err = sys.serve(t.Context(), l.Addr().String(), func(context.Context) error { t.Fatal("started without listener"); return nil }); err == nil {
		t.Fatal("bind conflict")
	}
}

func TestQueueSample(t *testing.T) {
	w, _, rows := fixture(t)
	ctx := t.Context()
	w.system = &system{metrics: telemetry.New()}
	if _, err := w.pool.Exec(ctx, `INSERT INTO messages(dialog_id,seq,telegram_message_id,sent_at,body,is_trigger,excluded)
 VALUES($1,1,1,now()-interval '10 seconds','secret',true,false),
 ($1,2,2,now(),'discussion',false,false),($1,3,3,now(),'excluded',true,true)`, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, "UPDATE messages SET pending_voice='{}' WHERE seq=2 AND dialog_id=$1", rows[0].ID); err != nil {
		t.Fatal(err)
	}
	w.sample(ctx)
	rec := httptest.NewRecorder()
	w.system.metrics.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "orpheus_telegram_voice_pending 1\n") || !strings.Contains(body, "orpheus_telegram_pending_inputs 1\n") || strings.Contains(body, "secret") || strings.Contains(body, "chat_id") || strings.Contains(body, "orpheus_telegram_oldest_input_age_seconds 0\n") {
		t.Fatal("incorrect queue metrics")
	}
}

type emptyPoller struct {
	*blockedBot
	count  int
	polled chan struct{}
}

func (p *emptyPoller) Poll(ctx context.Context, c telegram.Cursor) ([]telego.Update, telegram.Cursor, error) {
	p.count++
	if p.count == 1 {
		return nil, c, nil
	}
	close(p.polled)
	<-ctx.Done()
	return nil, c, ctx.Err()
}

func TestReadinessAndEmptyPoll(t *testing.T) {
	w, tg, _ := fixture(t)
	w.system = &system{metrics: telemetry.New()}
	b := w.bots[9]
	p := &emptyPoller{blockedBot: tg, polled: make(chan struct{})}
	b.client = p
	var err error
	b.inbox, err = dialog.NewInbox(w.pool, telego.User{ID: 9, Username: "OpsBot"}, nil, b.executor.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	w.bots[9] = b
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- w.run(ctx, ctx) }()
	defer func() {
		cancel()
		<-done
		if w.system.ready() {
			t.Fatal("still ready after stop")
		}
	}()
	select {
	case <-p.polled:
	case <-ctx.Done():
		t.Fatal("poll timeout")
	}
	rec := httptest.NewRecorder()
	w.system.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	metric := `orpheus_telegram_last_poll_timestamp_seconds{slot="1"} `
	if !w.system.ready() || !strings.Contains(rec.Body.String(), metric) || strings.Contains(rec.Body.String(), metric+"0\n") {
		t.Fatal("empty poll did not update metrics")
	}
	cancel()
	rec = httptest.NewRecorder()
	w.system.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 503 {
		t.Fatal("ready during cancellation")
	}
}

func TestConcurrentDrain(t *testing.T) {
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	started, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})

	sys := &system{metrics: telemetry.New()}
	sys.metrics.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	})
	done := make(chan error, 1)
	defer func() {
		close(joined)
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	go func() {
		done <- sys.listen(ctx, l, func(ctx context.Context) error {
			sys.running.Store(&workerState{ctx: ctx})
			<-ctx.Done()
			select {
			case <-joined:
			case <-time.After(4 * time.Second):
			}
			return ctx.Err()
		})
	}()
	result := make(chan error, 1)
	go func() {
		c := http.Client{Timeout: 7 * time.Second}
		resp, err := c.Get("http://" + l.Addr().String() + "/metrics")
		if err == nil {
			_ = resp.Body.Close()
		}
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("request did not start")
	}
	cancel()
	if sys.ready() {
		t.Fatal("still ready while workers exit")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", l.Addr().String(), 100*time.Millisecond)
		if err != nil {
			break
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("server accepting requests during worker shutdown")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if len(done) != 0 {
		t.Fatal("shutdown returned before workers")
	}
}
