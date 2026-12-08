// Command kite is a lightweight, secure agent runtime for coding and automation.
package main

import (
	"context"
	"os"

	"github.com/devmoos/kite/internal/cli"
)

func main() {
	os.Exit(cli.Main(context.Background(), os.Args[1:]))
}
