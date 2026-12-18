package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/devmoos/kite/internal/bots"
)

func init() {
	register(command{name: "bot", summary: "chat bots (Telegram, Discord, Slack): show whether each would run, or test its tokens",
		usage: "bot [status] | test [telegram|discord|slack]", run: cmdBot})
}

func cmdBot(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	online, only := false, ""
	switch args[0] {
	case "status":
	case "test":
		online = true
		if len(args) > 1 {
			only = args[1]
			if only != "telegram" && only != "discord" && only != "slack" {
				return fmt.Errorf("no bot called %q: telegram, discord or slack", only)
			}
		}
	default:
		return errors.New("usage: kite bot [status] | test [telegram|discord|slack]")
	}
	lines, ok := bots.Check(ctx, app.Cfg.Bots, app.Vault, online, only)
	for _, l := range lines {
		fmt.Fprintln(app.Out, l)
	}
	if !ok {
		return errors.New("a bot would stay off")
	}
	if !online {
		fmt.Fprintln(app.Out, "The bots run inside `kite serve`. `kite bot test` asks each service whether it takes the tokens.")
	}
	return nil
}
