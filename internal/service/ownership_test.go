package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestOwnershipHandoff(t *testing.T) {
	w, _, _ := fixture(t)
	cfg := w.pool.Config().ConnConfig
	cfg.RuntimeParams["application_name"] = uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	first, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close(context.Background()) }()
	if _, err := first.Exec(ctx, "SELECT pg_advisory_lock($1)", workerLock); err != nil {
		t.Fatal(err)
	}
	for _, abort := range []bool{true, false} {
		wait, stop := context.WithCancel(ctx)
		started := make(chan struct{})
		result := make(chan error, 1)
		go func() {
			result <- withOwnership(wait, cfg, func(run context.Context) error {
				close(started)
				<-run.Done()
				return run.Err()
			})
		}()
		var pid int
		for {
			err := w.pool.QueryRow(ctx, "SELECT pid FROM pg_stat_activity WHERE application_name=$1 AND pid<>$2 AND state='idle' AND query LIKE 'SELECT pg_try_advisory_lock%'", cfg.RuntimeParams["application_name"], first.PgConn().PID()).Scan(&pid)
			if err == nil {
				break
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				stop()
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		select {
		case <-started:
			stop()
			t.Fatal("started before acquiring worker lock")
		default:
		}
		if abort {
			stop()
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			continue
		}
		if err := first.Close(ctx); err != nil {
			stop()
			t.Fatal(err)
		}
		select {
		case <-started:
		case <-ctx.Done():
			stop()
			t.Fatal("no takeover")
		}
		if _, err := w.pool.Exec(ctx, "SELECT pg_terminate_backend($1)", pid); err != nil {
			stop()
			t.Fatal(err)
		}
		err := <-result
		stop()
		if err == nil || !strings.Contains(err.Error(), "lock connection lost") {
			t.Fatal("owner did not stop on connection loss", err)
		}
	}
	if err := withOwnership(ctx, cfg, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
