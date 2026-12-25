package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/orpheus-agents/orpheus-telegram/internal/agentbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/dialog"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
	"github.com/orpheus-agents/orpheus-telegram/internal/transcription"
)

// Run validates every bot and workflow before touching stored routes.
func Run(ctx context.Context, p config.Process, catalog *localize.Catalog) error {
	sys := &system{metrics: telemetry.New()}
	return sys.serve(ctx, p.Listen, func(ctx context.Context) error {
		pool, err := pgxpool.New(ctx, p.DatabaseURL)
		if err != nil {
			return errors.New("invalid database configuration")
		}
		defer pool.Close()
		core, err := connectOrpheus(ctx, p, true)
		if err != nil {
			return err
		}
		w, err := prepare(ctx, p, catalog, pool, sys.metrics, core)
		if err != nil {
			return err
		}
		w.system = sys

		return withOwnership(ctx, pool.Config().ConnConfig, w.run)
	})
}

// Validate builds the same routers and policies as Run without starting
// the pollers or reading any stored dialog.
func Validate(ctx context.Context, p config.Process, catalog *localize.Catalog) error {
	if _, err := pgxpool.ParseConfig(p.DatabaseURL); err != nil {
		return errors.New("invalid database configuration")
	}
	core, err := connectOrpheus(ctx, p, false)
	if err != nil {
		return err
	}
	_, err = prepare(ctx, p, catalog, nil, nil, core)
	return err
}

// Only serve waits for a temporary outage. The online validate command runs one pass.
func connectOrpheus(ctx context.Context, p config.Process, wait bool) (*orpheus.Client, error) {
	core, err := orpheus.New(p.OrpheusURL, p.OrpheusKey)
	if err != nil {
		if wait {
			slog.ErrorContext(ctx, "Orpheus configuration failed", "reason", err.Error())
		}
		return nil, err
	}
	for {
		retry, err := core.CheckWorkflows(ctx, p.CatalogTimeout, p.Workflows)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			return core, nil
		}
		if !wait {
			return nil, err
		}
		if !retry {
			slog.ErrorContext(ctx, "Workflow configuration failed", "reason", err.Error())
			return nil, err
		}
		slog.WarnContext(ctx, "Waiting for Orpheus catalogs", "reason", err.Error())
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func prepare(ctx context.Context, p config.Process, catalog *localize.Catalog, pool *pgxpool.Pool, metrics *telemetry.Metrics, core *orpheus.Client) (*workers, error) {
	box, err := agentbox.Open()
	if err != nil {
		return nil, err
	}
	var speech *transcription.Client
	slots := make(chan struct{}, 4)
	if v := p.Transcription; v.Key != "" {
		speech, err = transcription.New(v.BaseURL, v.ProxyURL, v.Key, v.Model)
		if err != nil {
			return nil, err
		}
		speech.Shutdown = ctx.Done()
	}
	bots, err := telegram.Connect(ctx, p)
	if err != nil {
		slog.ErrorContext(ctx, "Telegram configuration failed", "reason", err.Error())
		return nil, err
	}
	w := &workers{pool: pool, bots: make(map[int64]bot), wake: make(chan struct{}, 1), orphan: &dialog.Executor{DB: pool, Core: core, Catalog: catalog}}
	for id, b := range bots {
		routes, err := config.NewRoutes(id, b.Workflows)
		if err != nil {
			return nil, err
		}
		inbox, err := dialog.NewInbox(pool, b.User, b.Workflows, catalog)
		if err != nil {
			return nil, err
		}
		x := &dialog.Executor{DB: pool, Core: core, Catalog: catalog, Routes: routes, Policies: make(map[string]dialog.Policy), Telegram: b.Client, Capacity: &dialog.Capacity{}}
		if speech != nil {
			x.Voice = &dialog.VoiceWorker{Metrics: metrics, Router: inbox.Router(), Slots: slots, Transcribe: speech.Transcribe}
		}
		if box != nil {
			x.Box = box
		}
		for _, flow := range b.Workflows {
			policy, err := dialog.NewPolicy(flow, p.MaxRequestBytes, box != nil)
			if err != nil {
				return nil, err
			}
			x.Policies[flow.ID] = policy
		}
		w.bots[id] = bot{b.Client, inbox, x}
	}
	return w, nil
}
