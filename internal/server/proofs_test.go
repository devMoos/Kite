package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// The proof routes show where each learned artifact stands and take a
// person's decision: from an admin key, for a workspace the server may use.
func TestProofRoutes(t *testing.T) {
	cfg := config.Default()
	root := t.TempDir()
	cfg.Server.WorkspaceRoots = []string{root}
	cfg.Server.RatePerMinute = 100000
	cfg.Proof.Enabled = true
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	ctx := context.Background()
	ws := filepath.Join(root, "project")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	do := func(token, method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	_, admin, _ := st.CreateAPIKey(ctx, "admin")
	_, viewer, err := st.CreateAPIKeyWith(ctx, "viewer", "", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}

	m := memory.New(st, ws, "s1")
	m.ProofOnly = true
	if err := m.RecordEpisode(ctx, "a run", false, []string{"Run the linter before the tests"}, nil); err != nil {
		t.Fatal(err)
	}
	lessons, _ := st.ListMemories(ctx, ws, []string{memory.Lesson}, 0)
	name := "lesson:" + strconv.FormatInt(lessons[0].ID, 10)

	type view struct {
		Name    string `json:"name"`
		State   string `json:"state"`
		Used    bool   `json:"used"`
		What    string `json:"what"`
		Human   string `json:"human"`
		Note    string `json:"note"`
		Explain string `json:"explain"`
	}
	list := func(token string) (bool, []view) {
		t.Helper()
		rec := do(token, "GET", "/proofs?workspace="+url.QueryEscape(ws), nil)
		if rec.Code != 200 {
			t.Fatalf("GET /proofs: %d %s", rec.Code, rec.Body)
		}
		var out struct {
			Enabled bool   `json:"enabled"`
			Proofs  []view `json:"proofs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Enabled, out.Proofs
	}
	on, ps := list(viewer)
	if !on || len(ps) != 1 || ps[0].Name != name || ps[0].State != proof.Candidate || ps[0].Used || ps[0].What != "Run the linter before the tests" {
		t.Fatalf("list: %v %+v", on, ps)
	}

	body := map[string]string{"workspace": ws, "name": name, "decision": "approve", "note": "we always do"}
	if rec := do(viewer, "POST", "/proofs/decide", body); rec.Code != 403 {
		t.Fatalf("a viewer decided: %d %s", rec.Code, rec.Body)
	}
	if rec := do(admin, "POST", "/proofs/decide", map[string]string{"workspace": t.TempDir(), "name": name, "decision": "approve"}); rec.Code != 400 {
		t.Fatalf("a workspace outside the roots: %d %s", rec.Code, rec.Body)
	}
	if rec := do(admin, "GET", "/proofs?workspace="+url.QueryEscape(t.TempDir()), nil); rec.Code != 400 {
		t.Fatalf("list outside the roots: %d", rec.Code)
	}
	for _, bad := range []map[string]string{
		{"workspace": ws + string(filepath.Separator) + ".." + string(filepath.Separator) + "project", "name": name, "decision": "approve"},
		{"workspace": ws, "name": "lesson", "decision": "approve"},
		{"workspace": ws, "name": name, "decision": "promote"},
		{"workspace": ws, "name": "lesson:99999", "decision": "approve"},
	} {
		if rec := do(admin, "POST", "/proofs/decide", bad); rec.Code != 400 {
			t.Fatalf("%v: %d %s", bad, rec.Code, rec.Body)
		}
	}
	rec := do(admin, "POST", "/proofs/decide", body)
	var got view
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.State != proof.Admitted || !got.Used || got.Human != proof.HumanApproved || got.Note != "we always do" || got.Explain == "" {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	body["decision"] = "retire"
	if rec := do(admin, "POST", "/proofs/decide", body); rec.Code != 200 {
		t.Fatalf("retire: %d %s", rec.Code, rec.Body)
	}
	if _, ps = list(admin); ps[0].State != proof.Retired || ps[0].Used {
		t.Fatalf("after retiring: %+v", ps)
	}
}
