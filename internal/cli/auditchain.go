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
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/store"
)

// auditHead is the signed last line of an export: the chain's newest entry
// at that moment. Kept outside the database, it later shows whether the log
// was cut back or rewritten.
type auditHead struct {
	Seq       int64     `json:"seq"`
	Hash      string    `json:"hash"`
	Records   int       `json:"records"`
	Time      time.Time `json:"time"`
	Alg       string    `json:"alg"`
	PublicKey string    `json:"public_key"`
	Signature string    `json:"signature,omitempty"`
}

func (h auditHead) signedBytes() []byte {
	h.Signature = ""
	raw, _ := json.Marshal(h)
	return raw
}

// exportLine is one line of an export: a chain entry or, last, the head.
type exportLine struct {
	Entry *store.ChainEntry `json:"entry,omitempty"`
	Head  *auditHead        `json:"head,omitempty"`
}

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
	key, err := agent.ReceiptKey(app.Dir)
	if err != nil {
		return err
	}
	sig, serr := hex.DecodeString(h.Signature)
	pub, perr := hex.DecodeString(h.PublicKey)
	if serr != nil || perr != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, h.signedBytes(), sig) {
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

// auditExport is "kite audit export [--out file]": the chain as JSON lines
// with a signed head, for a log collector or an archive.
func auditExport(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("audit export", flag.ContinueOnError)
	out := fs.String("out", "", "write to this file instead of standard output")
	after := fs.Int64("after", 0, "only entries after this sequence number (from the head of an earlier export)")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	v, err := app.Store.VerifyAudit(ctx)
	if err != nil {
		return fmt.Errorf("not exported, the audit log does not verify: %w", err)
	}
	entries, err := app.Store.AuditChain(ctx, *after)
	if err != nil {
		return err
	}
	key, err := agent.ReceiptKey(app.Dir)
	if err != nil {
		return err
	}
	head := auditHead{Seq: v.HeadSeq, Hash: v.Head, Records: v.Records, Time: time.Now().UTC().Truncate(time.Second), Alg: agent.ReceiptAlg, PublicKey: agent.PublicKeyHex(key)}
	head.Signature = hex.EncodeToString(ed25519.Sign(key, head.signedBytes()))

	w := os.Stdout
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	for i := range entries {
		if err := enc.Encode(exportLine{Entry: &entries[i]}); err != nil {
			return err
		}
	}
	if err := enc.Encode(exportLine{Head: &head}); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if *out != "" {
		fmt.Printf("wrote %d entries and a signed head (entry %d) to %s\n", len(entries), head.Seq, *out)
	}
	return nil
}
