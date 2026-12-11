package auditexport

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	dest, head, err := Send(ctx, st, kiteDir, outDir, nil)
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
	if _, _, err := Send(ctx, st, kiteDir, srv.URL+"/audit?sig=private", headers); err != nil {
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
	if _, _, err := Send(ctx, st, kiteDir, refuse.URL, nil); err == nil {
		t.Fatal("an address that refused counts as sent")
	}
	if last := ReadLast(kiteDir); last.Error == "" || last.Seq != head.Seq {
		t.Fatalf("after a failure: %+v", last)
	}
	if _, _, err := Send(ctx, st, kiteDir, "http://example.com/audit", nil); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http to another machine: %v", err)
	}
	if _, err := Headers(map[string]string{"Authorization": "secret:missing"}, func(string) (string, bool) { return "", false }); err == nil {
		t.Error("a header whose secret is missing was accepted")
	}
}
