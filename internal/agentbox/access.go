// Package agentbox imports attachments into a running sandbox.
package agentbox

import (
	"context"
	"errors"
	"os"
	"path"
	"time"

	sdk "github.com/abox-dev/sdk/packages/go-sdk"
	"github.com/orpheus-agents/orpheus-telegram/internal/sandbox"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
)

type Access struct{ client *sdk.Client }

// Open returns nil when clarifications with files must wait for a new run.
func Open() (*Access, error) {
	key := os.Getenv("AGENTBOX_API_KEY")
	if key == "" {
		return nil, nil
	}
	options := []sdk.ClientOption{sdk.WithAPIKey(key)}
	if url := os.Getenv("AGENTBOX_API_URL"); url != "" {
		options = append(options, sdk.WithAPIURL(url))
	}
	client, err := sdk.NewClient(options...)
	if err != nil {
		return nil, errors.New("invalid AgentBox configuration")
	}
	return &Access{client}, nil
}

var ErrInactive = errors.New("sandbox or run no longer active")

type Target struct {
	ID, Workspace string
	Check         func(context.Context) (bool, error)
}

func (t Target) check(ctx context.Context) error {
	if t.ID == "" || !path.IsAbs(t.Workspace) || t.Check == nil {
		return ErrInactive
	}
	ok, err := t.Check(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInactive
	}
	return nil
}

func (a *Access) Import(ctx context.Context, t Target, m sandbox.Manifest, download sandbox.Download) error {
	if a == nil {
		return ErrInactive
	}
	timeout := time.Duration(m.Timeout) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := t.check(ctx); err != nil {
		return err
	}
	info, err := a.client.Sandboxes.Info(ctx, t.ID)
	if err != nil {
		return errors.New("cannot inspect AgentBox sandbox")
	}
	if info.State != sdk.SandboxRunning || info.SandboxID != t.ID {
		return ErrInactive
	}
	if err := t.check(ctx); err != nil {
		return err
	}
	lifetime := max(timeout, time.Until(info.EndAt)) + time.Minute
	box, err := a.client.Sandboxes.Connect(ctx, t.ID, &sdk.ConnectSandboxOptions{Timeout: lifetime})
	if err != nil {
		return errors.New("cannot connect to AgentBox sandbox")
	}
	if err := t.check(ctx); err != nil {
		return err
	}
	raw, err := m.Encode()
	if err != nil {
		return err
	}
	h, err := box.Commands.Start(ctx, "python3", &sdk.CommandOptions{
		Args: []string{"-I", "-c", sandbox.ImportScript(), "import"}, User: "user", Cwd: t.Workspace, Stdin: true,
		Env:       map[string]string{"ORPHEUS_WORKSPACE_PATH": t.Workspace, "ORPHEUS_TELEGRAM_REQUEST": raw},
		Streaming: &sdk.CommandStreamingOptions{},
	})
	if err != nil {
		return errors.New("cannot start Telegram file import")
	}
	if err := m.Stream(ctx, writer{ctx, h}, download, telegram.ErrTooLarge); err != nil {
		_ = h.CloseStdin(ctx)
		return errors.New("cannot transfer Telegram attachments")
	}
	if err := h.CloseStdin(ctx); err != nil {
		return errors.New("cannot finish Telegram transfer")
	}
	result, err := h.Wait(ctx)
	if err != nil || result.ExitCode != 0 {
		return errors.New("failed to import Telegram input")
	}
	return t.check(ctx)
}

type writer struct {
	ctx context.Context
	h   *sdk.CommandHandle
}

func (w writer) Write(p []byte) (int, error) { return w.h.Write(w.ctx, p) }
