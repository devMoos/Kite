package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/mcpserver"
	"github.com/devmoos/kite/internal/server"
)

func init() {
	register(command{name: "mcp", summary: "run Kite as an MCP server over stdio (for Claude Desktop, Claude Code, Cursor, VS Code)", usage: "mcp", run: cmdMCP})
}

func cmdMCP(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	// stdout carries the protocol: everything else goes to stderr
	roots := fmt.Sprint(app.Cfg.Server.WorkspaceRoots)
	if len(app.Cfg.Server.WorkspaceRoots) == 0 {
		roots = "your home directory"
	}
	fmt.Fprintf(os.Stderr, "kite mcp: serving on stdio (workspaces: %s; max permission: %s)\n", roots, app.Cfg.Server.MaxPermission)
	srv := server.New(agent.Deps{Config: app.Cfg, Store: app.Store, Vault: app.Vault, KiteDir: app.Dir})
	return mcpserver.New(srv, app.Store).Serve(ctx, os.Stdin, os.Stdout)
}
