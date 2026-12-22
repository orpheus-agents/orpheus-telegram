package telegram

import (
	"context"
	"fmt"
	"os"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

// Bot owns one poller per authenticated identity, including when several
// workflows reference the same bot through different environment names.
type Bot struct {
	User      telego.User
	Client    *Client
	Workflows []config.Workflow
}

func Connect(ctx context.Context, p config.Process) (map[int64]*Bot, error) {
	return resolveBots(ctx, p, NewClient)
}

func resolveBots(ctx context.Context, p config.Process, create func(string, string) (*Client, error)) (map[int64]*Bot, error) {
	bots := make(map[int64]*Bot)
	known := make(map[string]int64)
	for _, w := range p.Workflows {
		token := os.Getenv(w.Telegram.TokenEnv)
		id, ok := known[token]
		if !ok {
			client, err := create(token, p.ProxyURL)
			if err != nil {
				return nil, fmt.Errorf("workflow %s: %w", w.ID, err)
			}
			me, err := client.Me(ctx)
			if err != nil {
				return nil, fmt.Errorf("workflow %s: getMe: %w", w.ID, err)
			}
			id = me.ID
			known[token] = id
			if bots[id] == nil {
				bots[id] = &Bot{User: me, Client: client}
			}
		}
		if want := w.Telegram.BotID; want != nil && *want != id {
			return nil, fmt.Errorf("workflow %s: token belongs to bot %d, expected %d", w.ID, id, *want)
		}
		bots[id].Workflows = append(bots[id].Workflows, w)
	}
	for _, b := range bots {
		info, err := b.Client.bot.GetWebhookInfo(ctx)
		if err != nil {
			return nil, fmt.Errorf("bot %d: getWebhookInfo: %w", b.User.ID, safeError(ctx, err))
		}
		if info == nil {
			return nil, fmt.Errorf("bot %d: missing webhook status", b.User.ID)
		}
		if info.URL != "" {
			return nil, fmt.Errorf("bot %d: remove the webhook before starting long polling", b.User.ID)
		}
		if _, err := config.NewRoutes(b.User.ID, b.Workflows); err != nil {
			return nil, err
		}
	}
	return bots, nil
}
