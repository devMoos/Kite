package bots

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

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
	for _, p := range platforms(cfg, v) {
		out = append(out, startOne(ctx, p.name, p.cfg, be, st, v, p.mk))
	}
	return out
}

type platform struct {
	name string
	cfg  *config.Bot
	mk   func(token string) (Channel, error)
}

// platforms lists the bots the config asks for.
func platforms(cfg config.Bots, v *vault.Vault) []platform {
	var out []platform
	if cfg.Telegram != nil {
		out = append(out, platform{"telegram", cfg.Telegram, func(tok string) (Channel, error) { return NewTelegram(tok), nil }})
	}
	if cfg.Discord != nil {
		out = append(out, platform{"discord", cfg.Discord, func(tok string) (Channel, error) { return NewDiscord(tok), nil }})
	}
	if cfg.Slack != nil {
		out = append(out, platform{"slack", cfg.Slack, func(tok string) (Channel, error) {
			app, err := AppToken(v, cfg.Slack)
			if err != nil {
				return nil, err
			}
			return NewSlack(tok, app), nil
		}})
	}
	return out
}

// Check says, one line per configured bot, whether it would run: its
// configuration and its tokens in the vault. With online it also asks the
// service whether it takes the tokens. only, when set, names the one
// platform to look at. ok is false when any bot would stay off.
func Check(ctx context.Context, cfg config.Bots, v *vault.Vault, online bool, only string) (lines []string, ok bool) {
	ok = true
	for _, p := range platforms(cfg, v) {
		if only != "" && only != p.name {
			continue
		}
		line, err := checkOne(ctx, p, v, online)
		if err != nil {
			ok = false
			line = "off: " + err.Error()
		}
		lines = append(lines, p.name+": "+line)
	}
	if len(lines) == 0 {
		what := "no bots are configured"
		if only != "" {
			what, ok = "no bots."+only+" section in the config", false
		}
		lines = append(lines, what+"; docs/BOTS.md shows how to set one up")
	}
	return lines, ok
}

func checkOne(ctx context.Context, p platform, v *vault.Vault, online bool) (string, error) {
	tok, err := Token(v, p.name, p.cfg)
	if err != nil {
		return "", err
	}
	ch, err := p.mk(tok)
	if err != nil {
		return "", err
	}
	b, err := New(ch, *p.cfg, nil, nil)
	if err != nil {
		return "", err
	}
	line := fmt.Sprintf("configured (%d allowed users, projects: %v, %s)", len(b.allow), b.projects(), b.perm)
	if !online {
		return line, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if me, ok := ch.(interface {
		Me(context.Context) (string, error)
	}); ok {
		name, err := me.Me(ctx)
		if err != nil {
			return "", err
		}
		line = "works as " + name + " " + strings.TrimPrefix(line, "configured ")
	}
	if s, ok := ch.(interface{ Socket(context.Context) error }); ok {
		if err := s.Socket(ctx); err != nil {
			return "", err
		}
	}
	return line, nil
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
