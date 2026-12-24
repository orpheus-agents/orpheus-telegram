// Command orpheus-telegram runs the Telegram connector or manages its schema.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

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
	if len(args) == 1 && args[0] == "validate-workflows" {
		_, err := config.LoadWorkflowFiles()
		return err
	}
	if len(args) == 1 && args[0] == "healthcheck" {
		return healthcheck(ctx)
	}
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
		return errors.New("usage: orpheus-telegram [serve | validate | validate-workflows | healthcheck | migrate up | migrate down]")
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

func healthcheck(ctx context.Context) error {
	addr, err := config.ListenAddress()
	if err != nil {
		return err
	}
	host, port, _ := net.SplitHostPort(addr)
	hosts, err := probeHosts(host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, h := range hosts {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(h, port)+"/readyz", nil)
		if err != nil {
			return errors.New("invalid healthcheck address")
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		return errors.New("connector is not ready")
	}
	return errors.New("cannot reach connector")
}

func probeHosts(host string) ([]string, error) {
	if host == "" || host == "localhost" {
		return []string{"127.0.0.1", "::1"}, nil
	}
	ip := net.ParseIP(host)
	if ip.IsUnspecified() {
		if ip.To4() != nil {
			return []string{"127.0.0.1"}, nil
		}
		return []string{"::1"}, nil
	}
	if ip.IsLoopback() {
		return []string{ip.String()}, nil
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, errors.New("cannot list local addresses")
	}
	for _, addr := range addrs {
		if local, ok := addr.(*net.IPNet); ok && local.IP.Equal(ip) {
			return []string{ip.String()}, nil
		}
	}
	return nil, errors.New("healthcheck requires a local address")
}
