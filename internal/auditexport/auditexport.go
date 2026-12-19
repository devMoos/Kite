// Package auditexport writes the audit chain with a signed head, and sends
// it somewhere else.
//
// The chain in the database is an unkeyed hash: whoever can write the
// database can rewrite the records and the chain together, and it still
// verifies. What shows such a change is a head that was exported earlier and
// kept where that person cannot write. This package makes those copies.
package auditexport

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// Head is the signed last line of an export: the chain's newest entry at
// that moment.
type Head struct {
	Seq       int64     `json:"seq"`
	Hash      string    `json:"hash"`
	Records   int       `json:"records"`
	Time      time.Time `json:"time"`
	Alg       string    `json:"alg"`
	PublicKey string    `json:"public_key"`
	Signature string    `json:"signature,omitempty"`
}

// SignedBytes is what the signature covers.
func (h Head) SignedBytes() []byte {
	h.Signature = ""
	raw, _ := json.Marshal(h)
	return raw
}

// Line is one line of an export: a chain entry or, last, the head.
type Line struct {
	Entry *store.ChainEntry `json:"entry,omitempty"`
	Head  *Head             `json:"head,omitempty"`
}

// Write verifies the audit log and writes the chain entries after a sequence
// number, then the signed head, as JSON lines.
func Write(ctx context.Context, st *store.Store, vlt *vault.Vault, kiteDir string, w io.Writer, after int64) (*Head, int, error) {
	v, err := st.VerifyAudit(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("not exported, the audit log does not verify: %w", err)
	}
	entries, err := st.AuditChain(ctx, after)
	if err != nil {
		return nil, 0, err
	}
	key, err := agent.ReceiptKeyIn(vlt, kiteDir)
	if err != nil {
		return nil, 0, err
	}
	head := Head{Seq: v.HeadSeq, Hash: v.Head, Records: v.Records, Time: time.Now().UTC().Truncate(time.Second), Alg: agent.ReceiptAlg, PublicKey: agent.PublicKeyHex(key)}
	head.Signature = hex.EncodeToString(ed25519.Sign(key, head.SignedBytes()))
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	for i := range entries {
		if err := enc.Encode(Line{Entry: &entries[i]}); err != nil {
			return nil, 0, err
		}
	}
	if err := enc.Encode(Line{Head: &head}); err != nil {
		return nil, 0, err
	}
	return &head, len(entries), bw.Flush()
}

// Last is the record of the newest copy sent somewhere else.
type Last struct {
	Time  time.Time `json:"time"`
	Seq   int64     `json:"seq"`
	To    string    `json:"to"`
	Error string    `json:"error,omitempty"` // why the newest attempt failed, if it did
}

func lastPath(kiteDir string) string { return filepath.Join(kiteDir, "audit-export.json") }

// ReadLast returns the record of the newest copy, or nil when there is none.
func ReadLast(kiteDir string) *Last {
	raw, err := os.ReadFile(lastPath(kiteDir))
	if err != nil {
		return nil
	}
	var l Last
	if json.Unmarshal(raw, &l) != nil {
		return nil
	}
	return &l
}

func writeLast(kiteDir string, l Last) {
	if raw, err := json.Marshal(l); err == nil {
		_ = os.WriteFile(lastPath(kiteDir), raw, 0o600)
	}
}

// Send writes the whole chain and a signed head to a place outside the
// database: a directory (a new file each time), an http(s) address (one
// POST of JSON lines; headers are sent with it) or a syslog collector
// (syslog+tls://host, one message per entry, only those not sent before). It returns where the copy
// went. The outcome is recorded for `kite doctor`.
func Send(ctx context.Context, st *store.Store, vlt *vault.Vault, kiteDir, to string, headers map[string]string) (string, *Head, error) {
	var buf bytes.Buffer
	// a collector keeps what it got: it is sent only what came after
	var after int64
	if _, ok := isSyslog(to); ok {
		if prev := ReadLast(kiteDir); prev != nil && prev.To == redact(to) {
			after = prev.Seq
		}
	}
	head, _, err := Write(ctx, st, vlt, kiteDir, &buf, after)
	if err == nil {
		to, err = deliver(ctx, to, headers, buf.Bytes(), head)
	}
	if err != nil {
		prev := ReadLast(kiteDir)
		if prev == nil {
			prev = &Last{}
		}
		prev.Error = err.Error()
		writeLast(kiteDir, *prev)
		return "", nil, err
	}
	writeLast(kiteDir, Last{Time: head.Time, Seq: head.Seq, To: redact(to)})
	return to, head, nil
}

func deliver(ctx context.Context, to string, headers map[string]string, body []byte, head *Head) (string, error) {
	if to == "" {
		return "", errors.New("no place to export to")
	}
	if u, ok := isSyslog(to); ok {
		return to, deliverSyslog(ctx, u, body, head)
	}
	if u, err := url.Parse(to); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		if u.Scheme == "http" {
			if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
				return "", errors.New("the export address must be https (plain http is accepted only for this machine)")
			}
		}
		ctx, done := context.WithTimeout(ctx, 2*time.Minute)
		defer done()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Content-Type", "application/x-ndjson")
		req.Header.Set("Kite-Audit-Head", fmt.Sprintf("%d %s", head.Seq, head.Hash))
		hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := hc.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode > 299 {
			msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
			return "", fmt.Errorf("the export address answered HTTP %d %s", res.StatusCode, strings.TrimSpace(string(msg)))
		}
		return to, nil
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return "", err
	}
	name := filepath.Join(to, fmt.Sprintf("audit-%s-%d.jsonl", head.Time.Format("20060102T150405Z"), head.Seq))
	if err := os.WriteFile(name, body, 0o600); err != nil {
		return "", err
	}
	return name, nil
}

// redact drops what an address may carry besides the place itself.
func redact(to string) string {
	if u, err := url.Parse(to); err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "syslog" || u.Scheme == "syslog+tls") {
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		return u.String()
	}
	return to
}

// Headers resolves the configured headers: a value "secret:<name>" is read
// from the vault.
func Headers(configured map[string]string, secret func(name string) (string, bool)) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range configured {
		if name, ok := strings.CutPrefix(v, "secret:"); ok {
			val, found := secret(name)
			if !found {
				return nil, fmt.Errorf("audit.export_headers needs secret %q: run `kite secrets set %s`", name, name)
			}
			v = val
		}
		out[k] = v
	}
	return out, nil
}

// Due reports whether a copy should be made now: there is none yet, or the
// newest is older than every.
func Due(kiteDir string, every time.Duration) bool {
	l := ReadLast(kiteDir)
	return l == nil || l.Time.IsZero() || time.Since(l.Time) >= every
}

// Failed records why a copy could not be made, for `kite doctor`.
func Failed(kiteDir string, err error) {
	prev := ReadLast(kiteDir)
	if prev == nil {
		prev = &Last{}
	}
	prev.Error = err.Error()
	writeLast(kiteDir, *prev)
}
