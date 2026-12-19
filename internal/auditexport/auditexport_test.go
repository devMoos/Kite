package auditexport

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/store"
)

func readHead(t *testing.T, raw []byte) (*Head, int) {
	t.Helper()
	var head *Head
	entries := 0
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var l Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("a line is not JSON: %v", err)
		}
		if l.Entry != nil {
			entries++
		}
		if l.Head != nil {
			head = l.Head
		}
	}
	if head == nil {
		t.Fatal("the export has no head")
	}
	pub, _ := hex.DecodeString(head.PublicKey)
	sig, _ := hex.DecodeString(head.Signature)
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, head.SignedBytes(), sig) {
		t.Fatal("the head's signature does not verify")
	}
	return head, entries
}

func TestSendToADirectoryAndAnAddress(t *testing.T) {
	ctx := context.Background()
	kiteDir := t.TempDir()
	st, err := store.Open(filepath.Join(kiteDir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < 3; i++ {
		if _, err := st.Audit(ctx, store.AuditRecord{SessionID: "ses_1", Time: time.Now(), Tool: "run_shell", Decision: "allow", Reason: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	if !Due(kiteDir, time.Hour) {
		t.Error("with no copy yet, one is not due")
	}

	// a directory: a new file, readable back, signed
	outDir := filepath.Join(t.TempDir(), "copies")
	dest, head, err := Send(ctx, st, nil, kiteDir, outDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	got, entries := readHead(t, raw)
	if got.Seq != head.Seq || got.Hash != head.Hash || got.Records != 3 || entries == 0 {
		t.Fatalf("the file's head %+v with %d entries, sent %+v", got, entries, head)
	}
	if err := st.VerifyAuditHead(ctx, got.Seq, got.Hash); err != nil {
		t.Fatalf("the exported head is not in the log: %v", err)
	}
	last := ReadLast(kiteDir)
	if last == nil || last.Seq != head.Seq || last.Error != "" || Due(kiteDir, time.Hour) {
		t.Fatalf("the copy was not recorded: %+v", last)
	}

	// an address: one POST with the same content and the configured header
	var body []byte
	var auth, ctype string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		auth, ctype = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	headers, err := Headers(map[string]string{"Authorization": "secret:archive_token"}, func(n string) (string, bool) { return "Bearer t-1", n == "archive_token" })
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Send(ctx, st, nil, kiteDir, srv.URL+"/audit?sig=private", headers); err != nil {
		t.Fatal(err)
	}
	if h, _ := readHead(t, body); h.Hash != head.Hash || auth != "Bearer t-1" || ctype != "application/x-ndjson" {
		t.Fatalf("the address got head %s, Authorization %q, Content-Type %q", h.Hash, auth, ctype)
	}
	if last := ReadLast(kiteDir); strings.Contains(last.To, "private") {
		t.Errorf("the record keeps the query of the address: %s", last.To)
	}

	// a failure is recorded and the last good copy is kept
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "full", http.StatusInsufficientStorage) }))
	defer refuse.Close()
	if _, _, err := Send(ctx, st, nil, kiteDir, refuse.URL, nil); err == nil {
		t.Fatal("an address that refused counts as sent")
	}
	if last := ReadLast(kiteDir); last.Error == "" || last.Seq != head.Seq {
		t.Fatalf("after a failure: %+v", last)
	}
	if _, _, err := Send(ctx, st, nil, kiteDir, "http://example.com/audit", nil); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http to another machine: %v", err)
	}
	if _, err := Headers(map[string]string{"Authorization": "secret:missing"}, func(string) (string, bool) { return "", false }); err == nil {
		t.Error("a header whose secret is missing was accepted")
	}
}

// syslogFrames splits what a collector received into its messages
// (octet counting: "<length> <message>").
func syslogFrames(t *testing.T, raw []byte) []string {
	t.Helper()
	var out []string
	for len(raw) > 0 {
		sp := bytes.IndexByte(raw, ' ')
		if sp < 1 {
			t.Fatalf("no length before a message: %q", raw)
		}
		n, err := strconv.Atoi(string(raw[:sp]))
		if err != nil || n <= 0 || sp+1+n > len(raw) {
			t.Fatalf("a bad message length %q", raw[:sp])
		}
		out = append(out, string(raw[sp+1:sp+1+n]))
		raw = raw[sp+1+n:]
	}
	return out
}

// A syslog collector gets one RFC 5424 message per chain entry and one for
// the signed head, and after the first copy only what is new. Plain syslog
// to another machine is refused.
func TestSendToSyslog(t *testing.T) {
	ctx := context.Background()
	kiteDir := t.TempDir()
	st, err := store.Open(filepath.Join(kiteDir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	add := func(n int) {
		for i := 0; i < n; i++ {
			if _, err := st.Audit(ctx, store.AuditRecord{SessionID: "ses_1", Time: time.Now(), Tool: "run_shell", Decision: "allow", Reason: "test"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []byte, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			raw, _ := io.ReadAll(c)
			_ = c.Close()
			got <- raw
		}
	}()
	to := "syslog://ignored:pw@" + ln.Addr().String()
	// send returns the entries and the head the collector was given
	send := func() ([]store.ChainEntry, *Head) {
		t.Helper()
		if _, _, err := Send(ctx, st, nil, kiteDir, to, nil); err != nil {
			t.Fatal(err)
		}
		var entries []store.ChainEntry
		var head *Head
		for _, m := range syslogFrames(t, <-got) {
			// <PRI>VERSION TIMESTAMP HOSTNAME APP-NAME PROCID MSGID STRUCTURED-DATA MSG
			f := strings.SplitN(m, " ", 8)
			if len(f) != 8 || f[0] != "<110>1" || f[3] != "kite" || f[5] != "audit" || f[6] != "-" {
				t.Fatalf("not an RFC 5424 audit message: %q", m)
			}
			if _, err := time.Parse(time.RFC3339, f[1]); err != nil {
				t.Fatalf("the timestamp of %q: %v", m, err)
			}
			var l Line
			if err := json.Unmarshal([]byte(f[7]), &l); err != nil {
				t.Fatalf("the message of %q: %v", m, err)
			}
			if l.Entry != nil {
				entries = append(entries, *l.Entry)
			}
			if l.Head != nil {
				head = l.Head
			}
		}
		if head == nil {
			t.Fatal("no head was sent")
		}
		pub, _ := hex.DecodeString(head.PublicKey)
		sig, _ := hex.DecodeString(head.Signature)
		if !ed25519.Verify(pub, head.SignedBytes(), sig) {
			t.Fatal("the head's signature does not verify")
		}
		return entries, head
	}

	add(3)
	first, head := send()
	if len(first) == 0 || first[0].Seq != 1 || first[len(first)-1].Seq != head.Seq || head.Records != 3 {
		t.Fatalf("the first copy: %d entries, head %+v", len(first), head)
	}
	if last := ReadLast(kiteDir); last == nil || last.Seq != head.Seq || strings.Contains(last.To, "pw") {
		t.Fatalf("the copy was not recorded, or with the password: %+v", last)
	}
	// only what is new, and a fresh head
	add(2)
	second, head2 := send()
	if len(second) == 0 || second[0].Seq != head.Seq+1 || second[len(second)-1].Seq != head2.Seq || head2.Records != 5 {
		t.Fatalf("the second copy starts at %d after head %d: %d entries, head %+v", second[0].Seq, head.Seq, len(second), head2)
	}
	// nothing new: the head alone
	if third, head3 := send(); len(third) != 0 || head3.Hash != head2.Hash {
		t.Fatalf("with nothing new: %d entries, head %+v", len(third), head3)
	}

	// a collector that is not there: an error, and the next copy still
	// starts where the last good one ended
	_ = ln.Close()
	if _, _, err := Send(ctx, st, nil, kiteDir, to, nil); err == nil {
		t.Fatal("a copy to a closed collector succeeded")
	}
	if last := ReadLast(kiteDir); last == nil || last.Error == "" || last.Seq != head2.Seq {
		t.Fatalf("after a failed copy: %+v", last)
	}
	// plain syslog leaves this machine only inside TLS
	if _, _, err := Send(ctx, st, nil, kiteDir, "syslog://collector.example:514", nil); err == nil || !strings.Contains(err.Error(), "syslog+tls") {
		t.Fatalf("plain syslog to another machine: %v", err)
	}
}

// Over TLS the collector's certificate is checked: a collector with a
// certificate the machine trusts gets the copy, one it does not trust gets
// nothing.
func TestSendToSyslogOverTLS(t *testing.T) {
	ctx := context.Background()
	kiteDir := t.TempDir()
	st, err := store.Open(filepath.Join(kiteDir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Audit(ctx, store.AuditRecord{SessionID: "ses_1", Time: time.Now(), Tool: "run_shell", Decision: "allow", Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	// a certificate for 127.0.0.1, and the pool that trusts it
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS()
	defer web.Close()
	pool := x509.NewCertPool()
	pool.AddCert(web.Certificate())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: web.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []byte, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			raw, _ := io.ReadAll(c) // a failed handshake reads nothing
			_ = c.Close()
			got <- raw
		}
	}()
	to := "syslog+tls://" + ln.Addr().String()

	// not trusted: refused, and no message leaves
	if _, _, err := Send(ctx, st, nil, kiteDir, to, nil); err == nil {
		t.Fatal("a collector with an unknown certificate got the copy")
	}
	if raw := <-got; len(raw) != 0 {
		t.Fatalf("an untrusted collector received %q", raw)
	}
	if last := ReadLast(kiteDir); last == nil || last.Error == "" || last.Seq != 0 {
		t.Fatalf("after a refused collector: %+v", last)
	}

	// trusted: the whole chain and the head arrive
	old := syslogTLS
	syslogTLS = func(host string) *tls.Config {
		c := old(host)
		c.RootCAs = pool
		return c
	}
	defer func() { syslogTLS = old }()
	_, head, err := Send(ctx, st, nil, kiteDir, to, nil)
	if err != nil {
		t.Fatal(err)
	}
	msgs := syslogFrames(t, <-got)
	if len(msgs) < 2 || !strings.Contains(msgs[len(msgs)-1], head.Hash) || !strings.HasPrefix(msgs[0], "<110>1 ") {
		t.Fatalf("over TLS: %d messages, head %s: %q", len(msgs), head.Hash, msgs)
	}
	if last := ReadLast(kiteDir); last == nil || last.Error != "" || last.Seq != head.Seq {
		t.Fatalf("the copy was not recorded: %+v", last)
	}
}
