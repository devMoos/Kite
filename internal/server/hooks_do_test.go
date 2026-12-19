package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/hooks"
)

// A replay must not start a second run by spelling the signature in
// capitals (hex decodes either way, so the raw header differs) under a new
// delivery id, and the server must remember it across a restart: GitHub
// signs no timestamp, so a delivery stays valid for ever.
func TestWebhookReplayWithUppercaseSignatureIsDuplicate(t *testing.T) {
	s, _, key := hookServer(t)
	ws := t.TempDir()
	add, _ := json.Marshal(map[string]any{"name": "gh", "kind": "github", "workspace": ws, "task": "Triage {{event}}.", "events": []string{"issues"}})
	rec := send(s, "POST", "/hooks", key, "127.0.0.1:5000", nil, add)
	var made struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	h := &hooks.Hook{Name: "gh", Kind: "github", Secret: made.Secret}
	body := []byte(`{"action":"opened","issue":{"title":"x"}}`)
	now := time.Now()
	if rec := send(s, "POST", "/hooks/gh", "", "203.0.113.9:1", hooks.Sign(h, body, now, "issues", "a1"), body); rec.Code != 202 {
		t.Fatalf("first delivery: %d %s", rec.Code, rec.Body)
	}
	upper := func(id string) http.Header {
		hdr := hooks.Sign(h, body, now, "issues", id)
		sig := strings.TrimPrefix(hdr.Get("X-Hub-Signature-256"), "sha256=")
		hdr.Set("X-Hub-Signature-256", "sha256="+strings.ToUpper(sig))
		return hdr
	}
	if rec := send(s, "POST", "/hooks/gh", "", "203.0.113.9:1", upper("a2"), body); rec.Code == 202 || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("replay in capitals: %d %s", rec.Code, rec.Body)
	}
	// a restarted server, on the same database
	again := New(s.deps)
	if rec := send(again, "POST", "/hooks/gh", "", "203.0.113.9:1", upper("a3"), body); rec.Code == 202 || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("replay after a restart: %d %s", rec.Code, rec.Body)
	}
}
