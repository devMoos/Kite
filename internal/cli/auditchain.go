package cli

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/auditexport"
	"github.com/devmoos/kite/internal/store"
)

// auditHead is the signed last line of an export: the chain's newest entry
// at that moment. Kept outside the database, it later shows whether the log
// was cut back or rewritten.
type auditHead = auditexport.Head

// exportLine is one line of an export: a chain entry or, last, the head.
type exportLine = auditexport.Line

// auditVerify is "kite audit verify [--head file]".
func auditVerify(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	headFile := fs.String("head", "", "an export made earlier: also check that the log still contains its head")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	v, err := app.Store.VerifyAudit(ctx)
	if err != nil {
		return fmt.Errorf("the audit log does not verify: %w", err)
	}
	fmt.Printf("audit log intact: %d records, %d chain entries (%d records from before the chain are covered by one digest)\n", v.Records, v.Entries, v.Anchored)
	fmt.Printf("head: entry %d, %s\n", v.HeadSeq, v.Head)
	if *headFile == "" {
		fmt.Println("This shows edits, deletions and additions. To also show a log that was cut back, keep an export (kite audit export --out file) somewhere else and pass it with --head.")
		return nil
	}
	h, err := readAuditHead(*headFile)
	if err != nil {
		return err
	}
	key, err := agent.ReceiptKeyIn(app.Vault, app.Dir)
	if err != nil {
		return err
	}
	sig, serr := hex.DecodeString(h.Signature)
	pub, perr := hex.DecodeString(h.PublicKey)
	if serr != nil || perr != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, h.SignedBytes(), sig) {
		return errors.New("the head in that file has no valid signature")
	}
	if h.PublicKey != agent.PublicKeyHex(key) {
		return errors.New("the head in that file was signed by another installation")
	}
	if err := app.Store.VerifyAuditHead(ctx, h.Seq, h.Hash); err != nil {
		return fmt.Errorf("the audit log does not verify: %w", err)
	}
	fmt.Printf("the log still contains the head from %s (entry %d)\n", h.Time.Format("2006-01-02 15:04"), h.Seq)
	return nil
}

func readAuditHead(path string) (*auditHead, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var head *auditHead
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		var l exportLine
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.Head != nil {
			head = l.Head
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if head == nil {
		return nil, fmt.Errorf("%s has no head line: it is not an audit export", path)
	}
	return head, nil
}

// auditExport is "kite audit export [--out file | --to place]": the chain as
// JSON lines with a signed head, for a log collector or an archive.
func auditExport(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("audit export", flag.ContinueOnError)
	out := fs.String("out", "", "write to this file instead of standard output")
	to := fs.String("to", "", "send a full copy somewhere else: a directory (a new file each time), an https address (one POST) or syslog+tls://host (what it was not sent before); default audit.export_to")
	after := fs.Int64("after", 0, "only entries after this sequence number (from the head of an earlier export)")
	scheduled := fs.Bool("scheduled", false, "send to audit.export_to, as kite serve does on its own")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if *scheduled && *to == "" {
		if *to = app.Cfg.Audit.ExportTo; *to == "" {
			return errors.New("audit.export_to is not set in the configuration")
		}
	}
	if *to != "" {
		if *out != "" || *after != 0 {
			return errors.New("--to sends a full copy: it does not go with --out or --after")
		}
		headers, err := auditexport.Headers(app.Cfg.Audit.ExportHeaders, func(name string) (string, bool) {
			if app.Vault == nil {
				return "", false
			}
			v, ok, err := app.Vault.Get(name)
			return v, ok && err == nil
		})
		if err != nil {
			return err
		}
		dest, head, err := auditexport.Send(ctx, app.Store, app.Vault, app.Dir, *to, headers)
		if err != nil {
			return err
		}
		fmt.Printf("sent the audit chain and a signed head (entry %d) to %s\n", head.Seq, dest)
		return nil
	}
	w := os.Stdout
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	head, n, err := auditexport.Write(ctx, app.Store, app.Vault, app.Dir, w, *after)
	if err != nil {
		return err
	}
	if *out != "" {
		fmt.Printf("wrote %d entries and a signed head (entry %d) to %s\n", n, head.Seq, *out)
	}
	return nil
}

// cmdDB is "kite db backups | prune-backups [--keep N]". Before a schema
// change Kite copies the database; a copy keeps sessions, audit records and
// keys that were deleted afterwards.
func cmdDB(ctx context.Context, app *App, args []string) error {
	db := filepath.Join(app.Dir, "kite.db")
	if len(args) == 0 {
		args = []string{"backups"}
	}
	switch args[0] {
	case "backups", "list":
		bs, err := store.SchemaBackups(db)
		if err != nil {
			return err
		}
		if len(bs) == 0 {
			fmt.Println("no copies")
			return nil
		}
		for _, b := range bs {
			fmt.Printf("%s  (from before schema %d, %d KB)\n", b.Path, b.Schema, (b.Size+1023)/1024)
		}
		fmt.Printf("Kite keeps the newest %d. `kite db prune-backups --keep 0` removes them all.\n", store.KeepSchemaBackups)
		return nil
	case "prune-backups":
		fs := flag.NewFlagSet("db prune-backups", flag.ContinueOnError)
		keep := fs.Int("keep", store.KeepSchemaBackups, "how many of the newest copies to keep")
		if _, err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		removed, err := store.PruneSchemaBackups(db, *keep)
		for _, b := range removed {
			fmt.Println("removed", b.Path)
		}
		if err == nil && len(removed) == 0 {
			fmt.Println("nothing to remove")
		}
		return err
	}
	return fmt.Errorf("unknown db subcommand %q", args[0])
}
