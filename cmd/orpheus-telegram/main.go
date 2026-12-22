// Command orpheus-telegram runs the Telegram connector or manages its schema.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/service"
	"github.com/orpheus-agents/orpheus-telegram/migrations"
)

func main() {
	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "migrate" && (args[1] == "up" || args[1] == "down") {
		dsn := os.Getenv("DATABASE_URL")
		if dsn == "" {
			return errors.New("DATABASE_URL is required")
		}
		if err := migrations.Run(ctx, dsn, args[1]); err != nil {
			return errors.New("failed to migrate Telegram database")
		}
		return nil
	}
	if len(args) > 1 || len(args) == 1 && args[0] != "validate" && args[0] != "serve" {
		return errors.New("usage: orpheus-telegram [serve | validate | migrate up | migrate down]")
	}
	c, err := localize.Load()
	if err != nil {
		return err
	}
	p, err := config.LoadProcess()
	if err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "validate" {
		if err := service.Validate(ctx, p, c); err != nil {
			return err
		}
		return ctx.Err()
	}
	if err := service.Run(ctx, p, c); err != nil && ctx.Err() == nil {
		return errors.New("failed to start Telegram connector, check credentials, routes and database migrations")
	}
	return nil
}
