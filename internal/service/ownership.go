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
const (
	workerLock    int64 = 4857668146154
	probeInterval       = time.Second
	probeTimeout        = 2 * time.Second
	// Allow one detection window, five seconds to save delivery receipts
	// and a scheduling margin. This is a grace period, not a fencing token.
	takeoverGrace = probeInterval + probeTimeout + 5*time.Second + time.Second
)

func withOwnership(ctx context.Context, cfg *pgx.ConnConfig, run func(context.Context, context.Context) error) error {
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
	// A backend can die while its client is still polling on another socket.
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(takeoverGrace):
	}
	check, cancel := context.WithTimeout(ctx, probeTimeout)
	err = conn.Ping(check)
	cancel()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		return errors.New("worker lock connection lost before recovery")
	}
	// Stop admission immediately on shutdown. Keep probing the lock while
	// previously dispatched transcription requests finish and commit.
	drain, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	disarm := context.AfterFunc(ctx, func() {
		select {
		case <-drain.Done():
		case <-time.After(5 * time.Second):
			abort()
		}
	})
	defer disarm()
	ctx, stop := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-drain.Done():
				return
			case <-time.After(probeInterval):
			}
			// Canceling pgx during I/O can close the lock connection
			// before run has drained its workers.
			probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeTimeout)
			err := conn.Ping(probe)
			cancel()
			if err != nil {
				abort()
				stop(errors.New("worker lock connection lost"))
				return
			}
		}
	}()
	defer func() {
		abort()
		stop(nil)
		<-done
	}()
	err = run(ctx, drain)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}
