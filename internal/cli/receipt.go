package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/update"
	"github.com/devmoos/kite/internal/version"
)

func init() {
	register(command{name: "receipt", summary: "a checkable record of a run: hash chain over its events plus the invariant verdict", usage: "receipt <session-id> [--out file] | receipt --verify <file>", run: cmdReceipt})
	register(command{name: "update", summary: "check whether a newer Kite release exists", usage: "update", run: cmdUpdate})
}

func cmdReceipt(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("receipt", flag.ContinueOnError)
	verify := fs.String("verify", "", "check a receipt file against the stored log")
	out := fs.String("out", "", "write the receipt to this file instead of printing it")
	id, rest := splitID(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *verify != "" {
		b, err := os.ReadFile(*verify)
		if err != nil {
			return err
		}
		var r agent.Receipt
		if err := json.Unmarshal(b, &r); err != nil {
			return fmt.Errorf("%s: %w", *verify, err)
		}
		signed := "not signed, so its own fields are unprotected"
		if key, err := agent.ReceiptKey(app.Dir); err != nil {
			signed = "signature not checked: " + err.Error()
		} else if err := r.CheckSignature(key); err == nil {
			signed = "signed by this installation"
		} else if !errors.Is(err, agent.ErrUnsigned) {
			fmt.Fprintf(app.Out, "MISMATCH: %v\n", err)
			return exitError(1)
		}
		if err := agent.VerifyReceipt(ctx, app.Store, &r); err != nil {
			fmt.Fprintf(app.Out, "MISMATCH: %v\n", err)
			return exitError(1)
		}
		head := r.Head
		if len(head) > 16 {
			head = head[:16]
		}
		fmt.Fprintf(app.Out, "OK: the stored log of %s matches the receipt (%d events, head %s; %s)\n", r.SessionID, r.Events, head, signed)
		return nil
	}
	if id == "" && fs.NArg() > 0 {
		id = fs.Arg(0)
	}
	if id == "" {
		return errors.New("usage: kite receipt <session-id> [--out file] | kite receipt --verify <file>")
	}
	r, err := agent.MakeReceipt(ctx, app.Store, id)
	if err != nil {
		return err
	}
	if key, err := agent.ReceiptKey(app.Dir); err == nil {
		r.Sign(key)
	} else {
		fmt.Fprintf(app.Err, "warning: the receipt is not signed: %v\n", err)
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	if *out != "" {
		if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "wrote %s (%d events, invariants hold: %v)\n", *out, r.Events, r.OK)
		return nil
	}
	fmt.Fprintln(app.Out, string(b))
	return nil
}

func cmdUpdate(ctx context.Context, app *App, args []string) error {
	if !app.Cfg.Updates.Enabled() {
		fmt.Fprintln(app.Out, "the release check is turned off (updates.check: false in the config)")
		return nil
	}
	info := update.Check(ctx, app.Dir, version.Version, time.Minute)
	switch {
	case info.Available:
		fmt.Fprintf(app.Out, "Kite %s is available (you have %s)\n%s\n", info.Latest, info.Current, info.URL)
	case info.Error != "":
		fmt.Fprintf(app.Out, "could not check: %s\n", info.Error)
	case info.Latest == "":
		fmt.Fprintf(app.Out, "kite %s: no release has been published yet\n", info.Current)
	default:
		fmt.Fprintf(app.Out, "kite %s is up to date\n", info.Current)
	}
	return nil
}
