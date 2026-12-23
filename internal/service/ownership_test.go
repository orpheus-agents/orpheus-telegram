package service

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestOwnershipHandoff(t *testing.T) {
	w, _, _ := fixture(t)
	cfg := w.pool.Config().ConnConfig
	ctx, cancel := context.WithTimeout(t.Context(), 2*takeoverGrace+12*time.Second)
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
		cfg.RuntimeParams["application_name"] = uuid.NewString()
		wait, stop := context.WithCancel(ctx)
		started := make(chan struct{})
		result := make(chan error, 1)
		go func() {
			result <- withOwnership(wait, cfg, func(run, _ context.Context) error {
				close(started)
				<-run.Done()
				return run.Err()
			})
		}()
		var pid int
		for {
			err := w.pool.QueryRow(ctx, "SELECT pid FROM pg_stat_activity WHERE application_name=$1 AND state='idle' AND query LIKE 'SELECT pg_try_advisory_lock%'", cfg.RuntimeParams["application_name"]).Scan(&pid)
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
		var terminated bool
		if err := w.pool.QueryRow(ctx, "SELECT pg_terminate_backend($1)", pid).Scan(&terminated); err != nil || !terminated {
			stop()
			t.Fatal("could not terminate owner", pid, err)
		}
		// Start the replacement immediately, while the first owner's
		// poll is still blocked on its worker context.
		var oldErr error
		err := withOwnership(ctx, cfg, func(context.Context, context.Context) error {
			select {
			case oldErr = <-result:
			default:
				t.Error("recovered before old poller stopped")
			}
			return nil
		})
		stop()
		if err != nil {
			t.Fatal(err)
		}
		err = oldErr
		if err == nil || !strings.Contains(err.Error(), "lock connection lost") {
			t.Fatal("owner did not stop on connection loss", err)
		}
	}
}

type pausedProbe struct {
	net.Conn
	armed            atomic.Bool
	started, release chan struct{}
}

func (p *pausedProbe) Write(b []byte) (int, error) {
	if p.armed.CompareAndSwap(true, false) {
		close(p.started)
		<-p.release
	}
	return p.Conn.Write(b)
}

func TestShutdownDuringProbe(t *testing.T) {
	w, _, _ := fixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), takeoverGrace+10*time.Second)
	defer cancel()
	cfg := w.pool.Config().ConnConfig
	peer, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close(context.Background()) }()
	probe := &pausedProbe{started: make(chan struct{}), release: make(chan struct{})}
	dial := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		probe.Conn = conn
		return probe, nil
	}
	owner, stop := context.WithCancel(ctx)
	defer stop()
	draining := make(chan context.Context, 1)
	result := make(chan error, 1)
	go func() {
		result <- withOwnership(owner, cfg, func(run, drain context.Context) error {
			probe.armed.Store(true)
			<-run.Done()
			draining <- drain
			<-drain.Done()
			return run.Err()
		})
	}()
	select {
	case <-probe.started:
	case <-ctx.Done():
		close(probe.release)
		t.Fatal("no probe")
	}
	stop()
	close(probe.release)
	// Keep the callback draining while the probe returns.
	for range 10 {
		time.Sleep(20 * time.Millisecond)
		var acquired bool
		if err := peer.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", workerLock).Scan(&acquired); err != nil || acquired {
			t.Fatalf("acquired during shutdown=%t err=%v", acquired, err)
		}
	}
	drain := <-draining
	if drain.Err() != nil {
		t.Fatal("lost grace while lock was held")
	}
	// A later probe must still detect lock loss during shutdown.
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drain.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("did not abort drain after losing lock")
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// PostgreSQL may still be processing the connection close.
	if _, err := peer.Exec(ctx, "SELECT pg_advisory_lock($1)", workerLock); err != nil {
		t.Fatal(err)
	}
}
