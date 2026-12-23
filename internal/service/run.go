package service

import (
	"context"
	"errors"
	"log/slog"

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
	shutdown := ctx.Done() // Only the process signal, independent of lock loss and control commands.
	sys := &system{metrics: telemetry.New()}
	return sys.serve(ctx, p.Listen, func(ctx context.Context) error {
		pool, err := pgxpool.New(ctx, p.DatabaseURL)
		if err != nil {
			return errors.New("invalid database configuration")
		}
		defer pool.Close()
		w, err := prepare(ctx, p, catalog, pool, sys.metrics)
		if err != nil {
			return err
		}
		w.system = sys
		for _, b := range w.bots {
			if v := b.executor.Voice; v != nil {
				v.Shutdown = shutdown
			}
		}

		return withOwnership(ctx, pool.Config().ConnConfig, w.run)
	})
}

// Validate builds the same routers and policies as Run without starting
// the pollers or reading any stored dialog.
func Validate(ctx context.Context, p config.Process, catalog *localize.Catalog) error {
	if _, err := pgxpool.ParseConfig(p.DatabaseURL); err != nil {
		return errors.New("invalid database configuration")
	}
	_, err := prepare(ctx, p, catalog, nil, nil)
	return err
}

func prepare(ctx context.Context, p config.Process, catalog *localize.Catalog, pool *pgxpool.Pool, metrics *telemetry.Metrics) (*workers, error) {
	core, err := orpheus.New(p.OrpheusURL, p.OrpheusKey)
	if err != nil {
		return nil, err
	}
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
