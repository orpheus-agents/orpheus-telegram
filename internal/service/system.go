package service

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
)

type system struct {
	running atomic.Pointer[workerState]
	stop    context.CancelCauseFunc
	metrics *telemetry.Metrics
	slots   map[int64]string
}

type workerState struct{ ctx context.Context }

func (s *system) ready() bool {
	state := s.running.Load()
	return state != nil && state.ctx.Err() == nil
}

func (s *system) handler() http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"GET /health", "GET /healthz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	}
	for _, path := range []string{"GET /ready", "GET /readyz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			if !s.ready() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
	}
	mux.Handle("GET /metrics", s.metrics.Handler)
	return mux
}

func (s *system) serve(ctx context.Context, addr string, run func(context.Context) error) error {
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		slog.ErrorContext(ctx, "Cannot bind system HTTP listener", "address", addr)
		return errors.New("cannot bind LISTEN_ADDR")
	}
	return s.listen(ctx, l, run)
}

func (s *system) listen(ctx context.Context, l net.Listener, run func(context.Context) error) error {
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s.stop = cancel
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel(errors.New("system HTTP server failed"))
		}
	}()
	// Drain concurrently with workers recording in-flight send receipts.
	drained := make(chan struct{})
	context.AfterFunc(ctx, func() {
		defer close(drained)
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
		}
	})
	err := run(ctx)
	cause := context.Cause(ctx)
	cancel(nil)
	<-drained
	<-done
	if cause != nil {
		return cause
	}
	return err
}

func (w *workers) observe(ctx context.Context) {
	m := w.system.metrics
	w.system.slots = make(map[int64]string)
	for i, id := range slices.Sorted(maps.Keys(w.bots)) {
		slot := strconv.Itoa(i + 1)
		w.system.slots[id] = slot
		m.Poll.WithLabelValues(slot).Set(0)
		slog.InfoContext(ctx, "Telegram poller assigned", "bot_id", id, "slot", slot)
	}
	w.group.Go(func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			w.sample(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	w.system.running.Store(&workerState{ctx: ctx})
}

func (w *workers) sample(ctx context.Context) {
	m := w.system.metrics
	active := 0
	for _, b := range w.bots {
		active += b.executor.Capacity.Reserved()
	}
	m.Active.Set(float64(active))
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stats, err := db.New(w.pool).QueueStats(query)
	if err != nil {
		return
	}
	age := 0.0
	if stats.Waiting > 0 {
		age = max(0, float64(time.Now().Unix())-stats.Oldest)
	}
	m.VoicePending.Set(float64(stats.Voices))
	m.Waiting.Set(float64(stats.Waiting))
	m.Oldest.Set(age)
	m.Sampled.SetToCurrentTime()
}
