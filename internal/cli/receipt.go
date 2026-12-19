package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/update"
	"github.com/devmoos/kite/internal/version"
)

func init() {
	register(command{name: "receipt", summary: "a signed, checkable record of a run: hash chain over its events plus the invariant verdict", usage: "receipt <session-id> [--out file] | receipt --verify <file> [--pubkey <hex>] | receipt --public-key", run: cmdReceipt})
	register(command{name: "update", summary: "check whether a newer Kite release exists (--install installs it)", usage: "update [--install]", run: cmdUpdate})
}

func cmdReceipt(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("receipt", flag.ContinueOnError)
	verify := fs.String("verify", "", "check a receipt file against the stored log")
	out := fs.String("out", "", "write the receipt to this file instead of printing it")
	pubkey := fs.String("pubkey", "", "with --verify: the public key the receipt must be signed with (hex, from --public-key on the issuing machine)")
	showKey := fs.Bool("public-key", false, "print this installation's public receipt key")
	id, rest := splitID(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *showKey {
		key, err := agent.ReceiptKeyIn(app.Vault, app.Dir)
		if err != nil {
			return err
		}
		fmt.Fprintln(app.Out, agent.PublicKeyHex(key))
		return nil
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
		// 1. the receipt itself: needs no access to the run
		signed, intact := "", false
		local := ""
		if key, err := agent.ReceiptKeyIn(app.Vault, app.Dir); err == nil {
			local = agent.PublicKeyHex(key)
		}
		switch err := r.CheckSignature(*pubkey); {
		case errors.Is(err, agent.ErrUnsigned):
			signed = "not signed, so its own fields are unprotected"
		case err != nil:
			fmt.Fprintf(app.Out, "MISMATCH: %v\n", err)
			return exitError(1)
		case *pubkey != "":
			signed, intact = "signature valid, by the key you named", true
		case local != "" && strings.EqualFold(local, r.PublicKey):
			signed, intact = "signature valid, by this installation", true
		default:
			signed, intact = "signature valid, by key "+r.KeyID+" (not this installation's; name the key you expect with --pubkey)", true
		}
		// 2. the log it was made from, where that log is
		if _, err := app.Store.GetSession(ctx, r.SessionID); errors.Is(err, store.ErrNotFound) {
			if !intact {
				fmt.Fprintf(app.Out, "MISMATCH: the run %s is not on this machine and the receipt is %s: nothing vouches for it\n", r.SessionID, signed)
				return exitError(1)
			}
			fmt.Fprintf(app.Out, "OK: %s. The run %s is not stored on this machine, so its log was not compared (%d events, invariants hold: %v)\n", signed, r.SessionID, r.Events, r.OK)
			return nil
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
	if key, err := agent.ReceiptKeyIn(app.Vault, app.Dir); err == nil {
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
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	install := fs.Bool("install", false, "download the newer release, check its checksum and replace this binary")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	info := update.Check(ctx, app.Dir, version.Version, time.Minute)
	switch {
	case info.Available && *install:
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "installing Kite %s (you have %s)...\n", info.Latest, info.Current)
		path, err := update.Install(ctx, info.Latest, exe)
		if err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "Kite %s installed at %s\n", info.Latest, path)
	case info.Available:
		fmt.Fprintf(app.Out, "Kite %s is available (you have %s)\n%s\n", info.Latest, info.Current, info.URL)
		exe, _ := os.Executable()
		if m, cmd := update.Manager(exe); m != "" {
			fmt.Fprintf(app.Out, "update it with: %s\n", cmd)
		} else {
			fmt.Fprintln(app.Out, "install it with: kite update --install")
		}
	case info.Error != "":
		fmt.Fprintf(app.Out, "could not check: %s\n", info.Error)
	case info.Latest == "":
		fmt.Fprintf(app.Out, "kite %s: no release has been published yet\n", info.Current)
	default:
		fmt.Fprintf(app.Out, "kite %s is up to date\n", info.Current)
	}
	return nil
}
