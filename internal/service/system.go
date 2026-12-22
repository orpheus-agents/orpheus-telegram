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
	ready   atomic.Bool
	metrics *telemetry.Metrics
	slots   map[int64]string
}

func (s *system) handler() http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"GET /health", "GET /healthz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	}
	for _, path := range []string{"GET /ready", "GET /readyz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			if !s.ready.Load() {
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
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel(errors.New("system HTTP server failed"))
		}
	}()
	err = run(ctx)
	s.ready.Store(false)
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if e := srv.Shutdown(shutdown); e != nil {
		_ = srv.Close()
		if err == nil {
			err = e
		}
	}
	<-done
	if cause := context.Cause(ctx); cause != nil {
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
	w.system.ready.Store(true)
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
	m.Waiting.Set(float64(stats.Waiting))
	m.Oldest.Set(age)
	m.Sampled.SetToCurrentTime()
}
