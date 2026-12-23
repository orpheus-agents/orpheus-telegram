package dialog

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

type deadlineProbe struct {
	t                 *testing.T
	budget            time.Duration
	acquired, queried bool
}

func (p *deadlineProbe) check(ctx context.Context) {
	end, ok := ctx.Deadline()
	if left := time.Until(end); !ok || left > p.budget || left < p.budget-time.Second {
		p.t.Errorf("deadline set=%t, remaining=%s, budget=%s", ok, left, p.budget)
	}
}

func (p *deadlineProbe) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	p.acquired = true
	p.check(ctx)
	return ctx
}
func (*deadlineProbe) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}
func (p *deadlineProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	p.queried = true
	p.check(ctx)
	return ctx
}
func (*deadlineProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestInboxDeadlines(t *testing.T) {
	cfg := database(t).Config()
	probe := &deadlineProbe{t: t, budget: 5 * time.Second}
	cfg.ConnConfig.Tracer = probe
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	in := &Inbox{pool: pool, botID: 99}
	if _, err := in.Cursor(t.Context()); err != nil || !probe.acquired || !probe.queried {
		t.Fatal("cursor", err)
	}
	*probe = deadlineProbe{t: t, budget: 30 * time.Second}
	page := []telego.Update{{UpdateID: 1}}
	if _, err := in.Accept(t.Context(), page, telegram.Cursor{Offset: 2, LastUpdate: time.Now()}); err != nil || !probe.acquired || !probe.queried {
		t.Fatal("page", err)
	}
}
