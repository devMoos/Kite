package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// `kite proof check` sets aside what was proven with another model, retires
// what no longer exists and leaves the rest.
func TestProofCheckSetsAsideWhatNoLongerStands(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws := t.TempDir()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"p": {BaseURL: "http://127.0.0.1:1", Local: true}}
	cfg.Models = map[string]config.Model{"new": {Provider: "p", ID: "model-2"}}
	cfg.Tiers = map[string][]string{"standard": {"new"}}
	var out bytes.Buffer
	app := &App{Dir: t.TempDir(), Cfg: cfg, Store: st, Out: &out, Err: &out}

	admit := func(text, model string) (int64, string) {
		t.Helper()
		id, err := memory.New(st, ws, "").Remember(ctx, memory.Lesson, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		ref := strconv.FormatInt(id, 10)
		p, err := st.ProposeProof(ctx, ws, store.ProofLesson, ref, proof.Hash([]byte(text)))
		if err != nil {
			t.Fatal(err)
		}
		env := proof.Env{ModelProvider: "p", Model: model}
		js, _ := proof.CanonicalValue(env)
		if err := st.MoveProof(ctx, p.ID, proof.Candidate, proof.Admitted, env.ID(), string(js), `{"decision":"admit"}`); err != nil {
			t.Fatal(err)
		}
		return id, ref
	}
	_, same := admit("proven with the model in use", "model-2")
	_, old := admit("proven with an older model", "model-1")
	goneID, gone := admit("deleted since", "model-2")
	if ok, err := st.DeleteMemory(ctx, goneID); err != nil || !ok {
		t.Fatal(err)
	}

	if err := proofCheck(ctx, app, ws, ""); err != nil {
		t.Fatal(err)
	}
	state := func(ref string) string {
		p, err := st.Proof(ctx, ws, store.ProofLesson, ref)
		if err != nil || p == nil {
			t.Fatalf("%s: %v", ref, err)
		}
		return p.State
	}
	if state(same) != proof.Admitted || state(old) != proof.Revalidating || state(gone) != proof.Retired {
		t.Fatalf("states: %s %s %s\n%s", state(same), state(old), state(gone), out.String())
	}
	if !strings.Contains(out.String(), "model-1") || !strings.Contains(out.String(), "1 admitted artifact(s) still stand, 2 set aside") {
		t.Fatalf("output: %s", out.String())
	}
	out.Reset()
	if err := proofList(ctx, app, ws); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lesson:" + same, proof.Revalidating, "(gone)", "proof is off"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list lacks %q:\n%s", want, out.String())
		}
	}
	if _, err := proofEnv(app, ws, "nope", ""); err == nil {
		t.Error("an unknown model was accepted")
	}
	if _, _, err := proofOf(ctx, app, ws, "widget:1"); err == nil {
		t.Error("an unknown kind was accepted")
	}
	if p, text, err := proofOf(ctx, app, ws, "lesson:"+same); err != nil || p == nil || text != "proven with the model in use" {
		t.Errorf("%+v %q %v", p, text, err)
	}
}
