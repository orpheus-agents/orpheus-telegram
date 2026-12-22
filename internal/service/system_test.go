package service

import (
	"context"
	"net"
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
		sys.ready.Store(ready)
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
	w.sample(ctx)
	rec := httptest.NewRecorder()
	w.system.metrics.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "orpheus_telegram_pending_inputs 1\n") || strings.Contains(body, "secret") || strings.Contains(body, "chat_id") || strings.Contains(body, "orpheus_telegram_oldest_input_age_seconds 0\n") {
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
	go func() { done <- w.run(ctx) }()
	defer func() {
		cancel()
		<-done
		if w.system.ready.Load() {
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
	if !w.system.ready.Load() || !strings.Contains(rec.Body.String(), metric) || strings.Contains(rec.Body.String(), metric+"0\n") {
		t.Fatal("empty poll did not update metrics")
	}
}
