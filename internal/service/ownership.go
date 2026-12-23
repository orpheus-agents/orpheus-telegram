package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recovery visits every bot in this database, including removed bots.
// Keep the session lock on a dedicated connection until all workers exit.
const workerLock int64 = 4857668146154

func withOwnership(ctx context.Context, cfg *pgx.ConnConfig, run func(context.Context) error) error {
	connect, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := pgx.ConnectConfig(connect, cfg)
	cancel()
	if err != nil {
		return errors.New("cannot connect to Telegram database for worker lock")
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()

	for waiting := false; ; waiting = true {
		var acquired bool
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := conn.QueryRow(attempt, "SELECT pg_try_advisory_lock($1)", workerLock).Scan(&acquired)
		cancel()
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			return errors.New("cannot acquire Telegram worker lock")
		}
		if acquired {
			break
		}
		if !waiting {
			slog.InfoContext(ctx, "Waiting for Telegram worker lock")
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Second):
		}
	}
	slog.InfoContext(ctx, "Telegram worker lock acquired")
	ctx, stop := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := conn.Ping(probe)
			cancel()
			if err != nil {
				stop(errors.New("worker lock connection lost"))
				return
			}
		}
	}()
	defer func() {
		stop(nil)
		<-done
	}()
	err = run(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}
