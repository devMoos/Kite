package bots

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// Token reads a bot's token from its connection in the vault.
func Token(v *vault.Vault, platform string, cfg *config.Bot) (string, error) {
	name := cfg.Connection
	if name == "" {
		name = platform
	}
	if v == nil || !v.Unlocked() {
		return "", fmt.Errorf("the vault is locked: the %s bot needs its token from connection %q", platform, name)
	}
	c, err := connect.NewStore(v).Get(name)
	if err != nil {
		return "", fmt.Errorf("connection %q: %v (add it with: kite connect add %s)", name, err, platform)
	}
	if c.Token == "" {
		return "", fmt.Errorf("connection %q has no token", name)
	}
	return c.Token, nil
}

// AppToken reads the Slack app-level token (xapp-...) that opens the Socket
// Mode connection, from the connection app_connection names.
func AppToken(v *vault.Vault, cfg *config.Bot) (string, error) {
	name := cfg.AppConnection
	if name == "" {
		name = "slack-app"
	}
	c, err := connect.NewStore(v).Get(name)
	if err != nil {
		return "", fmt.Errorf("connection %q: %v (add the app-level token with: kite connect add slack --name %s --no-test)", name, err, name)
	}
	if !strings.HasPrefix(c.Token, "xapp-") {
		return "", fmt.Errorf("connection %q does not hold an app-level token (it starts with xapp-)", name)
	}
	return c.Token, nil
}

// Start starts every configured bot in the background and returns a line
// for each, saying whether it runs.
func Start(ctx context.Context, cfg config.Bots, be Backend, st *store.Store, v *vault.Vault) []string {
	var out []string
	if cfg.Telegram != nil {
		out = append(out, startOne(ctx, "telegram", cfg.Telegram, be, st, v, func(tok string) (Channel, error) { return NewTelegram(tok), nil }))
	}
	if cfg.Discord != nil {
		out = append(out, startOne(ctx, "discord", cfg.Discord, be, st, v, func(tok string) (Channel, error) { return NewDiscord(tok), nil }))
	}
	if cfg.Slack != nil {
		out = append(out, startOne(ctx, "slack", cfg.Slack, be, st, v, func(tok string) (Channel, error) {
			app, err := AppToken(v, cfg.Slack)
			if err != nil {
				return nil, err
			}
			return NewSlack(tok, app), nil
		}))
	}
	return out
}

func startOne(ctx context.Context, platform string, cfg *config.Bot, be Backend, st *store.Store, v *vault.Vault, mk func(string) (Channel, error)) string {
	tok, err := Token(v, platform, cfg)
	if err != nil {
		return platform + " bot: off: " + err.Error()
	}
	ch, err := mk(tok)
	if err != nil {
		return platform + " bot: off: " + err.Error()
	}
	b, err := New(ch, *cfg, be, st)
	if err != nil {
		return platform + " bot: off: " + err.Error()
	}
	go func() {
		if err := b.Run(ctx); err != nil && ctx.Err() == nil {
			log.Printf("%s bot stopped: %v", platform, err)
		}
	}()
	return fmt.Sprintf("%s bot: on (%d allowed users, projects: %v, %s)", platform, len(b.allow), b.projects(), b.perm)
}
