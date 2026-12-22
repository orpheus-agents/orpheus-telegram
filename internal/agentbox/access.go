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
	if _, missing := errors.AsType[*sdk.SandboxNotFoundError](err); missing {
		return ErrInactive
	}
	if err != nil {
		return errors.New("cannot inspect AgentBox sandbox")
	}
	if info.State != sdk.SandboxRunning || info.SandboxID != t.ID {
		return ErrInactive
	}
	if err := t.check(ctx); err != nil {
		return err
	}
	lifetime := max(timeout, time.Until(info.EndAt).Truncate(time.Second))
	box, err := a.client.Sandboxes.Connect(ctx, t.ID, &sdk.ConnectSandboxOptions{Timeout: lifetime})
	if err != nil {
		return errors.New("cannot connect to AgentBox sandbox")
	}
	if box.ID != t.ID {
		return ErrInactive
	}
	if err := t.check(ctx); err != nil {
		return err
	}
	raw, err := m.Encode()
	if err != nil {
		return err
	}
	var ack receipt
	h, err := box.Commands.Start(ctx, "python3", &sdk.CommandOptions{
		Args: []string{"-I", "-c", sandbox.ImportScript(), "import"}, Cwd: t.Workspace, Stdin: true,
		Env:       map[string]string{"ORPHEUS_WORKSPACE_PATH": t.Workspace, "ORPHEUS_TELEGRAM_REQUEST": raw},
		Streaming: &sdk.CommandStreamingOptions{}, OnStdout: ack.record,
	})
	if err != nil {
		return errors.New("cannot start Telegram file import")
	}
	return t.transfer(ctx, h, m, download, &ack)
}

// Keep at most one byte more than the expected acknowledgment. A clean
// end of the RPC alone does not confirm the remote hook completed.
type receipt []byte

func (r *receipt) record(chunk []byte) {
	*r = append(*r, chunk[:min(len(chunk), 4-len(*r))]...)
}

type command interface {
	Write(context.Context, []byte) (int, error)
	CloseStdin(context.Context) error
	Wait(context.Context) (sdk.CommandResult, error)
	Kill(context.Context) error
}

func (t Target) transfer(ctx context.Context, h command, m sandbox.Manifest, download sandbox.Download, ack *receipt) error {
	completed := false
	defer func() {
		if !completed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_ = h.Kill(cleanup)
		}
	}()
	w := &writer{ctx: ctx, h: h, target: t}
	fetch := func(ctx context.Context, id string, size, limit int64) ([]byte, error) {
		// Recheck after each download, before even its frame header is sent.
		w.checked = time.Time{}
		return download(ctx, id, size, limit)
	}
	if err := m.Stream(ctx, w, fetch, telegram.ErrTooLarge); err != nil {
		if errors.Is(err, ErrInactive) {
			return ErrInactive
		}
		return errors.New("cannot transfer Telegram attachments")
	}
	if err := h.CloseStdin(ctx); err != nil {
		return errors.New("cannot finish Telegram transfer")
	}
	result, err := h.Wait(ctx)
	if err != nil || result.ExitCode != 0 || string(*ack) != "OK\n" {
		return errors.New("unconfirmed Telegram import")
	}
	completed = true
	return t.check(ctx)
}

type writer struct {
	ctx     context.Context
	h       command
	target  Target
	checked time.Time
}

func (w *writer) Write(p []byte) (int, error) {
	if time.Since(w.checked) >= time.Second {
		if err := w.target.check(w.ctx); err != nil {
			return 0, err
		}
		w.checked = time.Now()
	}
	return w.h.Write(w.ctx, p)
}
