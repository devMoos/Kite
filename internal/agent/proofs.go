package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/skills"
	"github.com/devmoos/kite/internal/store"
)

// ProofArtifactText returns what a proof is about: the text of a lesson or
// the instructions of a skill. found is false when it is no longer there.
func ProofArtifactText(ctx context.Context, st *store.Store, kiteDir, ws, kind, ref string) (text string, found bool, err error) {
	switch kind {
	case store.ProofLesson:
		id, err := strconv.ParseInt(ref, 10, 64)
		if err != nil {
			return "", false, fmt.Errorf("a lesson is named by its number (kite memory list): %q", ref)
		}
		all, err := st.ListMemories(ctx, ws, []string{memory.Lesson}, 0)
		if err != nil {
			return "", false, err
		}
		for _, m := range all {
			if m.ID == id {
				return m.Content, true, nil
			}
		}
		return "", false, nil
	case store.ProofSkill:
		for _, sk := range skills.Load(ws, kiteDir) {
			if sk.Name == ref {
				body, err := skills.Body(sk)
				return body, err == nil, err
			}
		}
		return "", false, nil
	}
	return "", false, fmt.Errorf("name it lesson:<id> or skill:<name>, not %q", kind+":"+ref)
}

// ProofEnv is the environment a verdict holds in: the model that runs use.
// An empty alias means the first model of the standard tier.
func ProofEnv(cfg *config.Config, alias, suiteHash string) (proof.Env, error) {
	if alias == "" {
		if tier := cfg.Tiers["standard"]; len(tier) > 0 {
			alias = tier[0]
		}
	}
	m, ok := cfg.Models[alias]
	if !ok {
		return proof.Env{}, fmt.Errorf("no model %q in the configuration (name one with --model)", alias)
	}
	return proof.Env{ModelProvider: m.Provider, Model: m.ID, Suite: suiteHash}, nil
}

// ProofChange is one artifact a check took out of use.
type ProofChange struct {
	Name string `json:"name"` // lesson:12, skill:release
	To   string `json:"to"`   // the state it is in now
	Why  string `json:"why"`
}

// CheckProofs sets aside every admitted artifact of a workspace whose proof
// no longer stands: it is gone (retired), its text changed, or it was
// proven with another model than now (both: revalidating). now may be nil
// when the model in use is not known; the model is then not compared.
//
// What a person admitted without a test does not depend on the model, as a
// lesson a person wrote does not: only a change of its text sets it aside.
func CheckProofs(ctx context.Context, st *store.Store, kiteDir, ws string, now *proof.Env) (held int, changes []ProofChange, err error) {
	all, err := st.ListProofs(ctx, ws)
	if err != nil {
		return 0, nil, err
	}
	for _, p := range all {
		if p.State != proof.Admitted {
			continue
		}
		name := p.Kind + ":" + p.Ref
		text, found, err := ProofArtifactText(ctx, st, kiteDir, ws, p.Kind, p.Ref)
		if err != nil {
			return held, changes, err
		}
		if !found {
			if err := st.MoveProof(ctx, p.ID, proof.Admitted, proof.Retired, "", "", ""); err != nil {
				return held, changes, err
			}
			changes = append(changes, ProofChange{Name: name, To: proof.Retired, Why: "it no longer exists"})
			continue
		}
		var was proof.Env
		_ = json.Unmarshal([]byte(p.Env), &was)
		var verdict proof.Test
		_ = json.Unmarshal([]byte(p.Verdict), &verdict)
		why := ""
		switch {
		case proof.Hash([]byte(text)) != p.ContentHash:
			why = "its text changed since it was proven"
		case now != nil && verdict.Human != proof.HumanApproved && !was.SameModel(*now):
			why = fmt.Sprintf("it was proven with %s, runs now use %s", was.Model, now.Model)
		}
		if why == "" {
			held++
			continue
		}
		if err := st.MoveProof(ctx, p.ID, proof.Admitted, proof.Revalidating, "", "", ""); err != nil {
			return held, changes, err
		}
		changes = append(changes, ProofChange{Name: name, To: proof.Revalidating, Why: why})
	}
	return held, changes, nil
}

// Decisions a person can make about an artifact.
const (
	ProofApprove = "approve"
	ProofReject  = "reject"
	ProofRetire  = "retire"
)

// DecideProof records a person's decision about an artifact, for the cases
// a test cannot settle: a suite that cannot tell the artifact apart, or a
// lesson that is plainly right or plainly wrong. approve admits it as it
// reads now, reject turns a candidate away, retire takes it out for good.
// The verdict keeps the test that was run before, if any, and says that a
// person decided.
func DecideProof(ctx context.Context, st *store.Store, kiteDir, ws, kind, ref, decision, note string) (*store.Proof, error) {
	name := kind + ":" + ref
	text, found, err := ProofArtifactText(ctx, st, kiteDir, ws, kind, ref)
	if err != nil {
		return nil, err
	}
	note = strings.TrimSpace(note)
	if len(note) > 500 {
		return nil, errors.New("the note is longer than 500 characters")
	}
	var p *store.Proof
	if decision == ProofApprove {
		if !found {
			return nil, fmt.Errorf("there is no %s", name)
		}
		// as it reads now: changed text makes it a candidate with no verdict
		p, err = st.ProposeProof(ctx, ws, kind, ref, proof.Hash([]byte(text)))
	} else {
		p, err = st.Proof(ctx, ws, kind, ref)
	}
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s was never put forward", name)
	}
	if p.State == proof.Retired || p.State == proof.Superseded {
		return nil, fmt.Errorf("%s is %s and stays so", name, p.State)
	}
	verdict := func(human string) (string, error) {
		t := proof.NewTest(proof.Rule{})
		if p.Verdict != "" {
			_ = json.Unmarshal([]byte(p.Verdict), t)
		}
		t.Human, t.Note = human, note
		js, err := json.Marshal(t)
		return string(js), err
	}
	switch decision {
	case ProofApprove:
		if p.State == proof.Admitted {
			return nil, fmt.Errorf("%s is admitted already", name)
		}
		js, err := verdict(proof.HumanApproved)
		if err != nil {
			return nil, err
		}
		if p.State == proof.Rejected {
			if err := st.MoveProof(ctx, p.ID, proof.Rejected, proof.Candidate, "", "", ""); err != nil {
				return nil, err
			}
			p.State = proof.Candidate
		}
		err = st.MoveProof(ctx, p.ID, p.State, proof.Admitted, p.EnvID, p.Env, js)
	case ProofReject:
		if p.State != proof.Candidate {
			return nil, fmt.Errorf("%s is %s: only a candidate can be rejected (retire takes it out for good)", name, p.State)
		}
		js, verr := verdict(proof.HumanRejected)
		if verr != nil {
			return nil, verr
		}
		err = st.MoveProof(ctx, p.ID, proof.Candidate, proof.Rejected, p.EnvID, p.Env, js)
	case ProofRetire:
		err = st.MoveProof(ctx, p.ID, p.State, proof.Retired, "", "", "")
	default:
		return nil, fmt.Errorf("unknown decision %q (approve, reject, retire)", decision)
	}
	if err != nil {
		return nil, err
	}
	return st.Proof(ctx, ws, kind, ref)
}

// checkProofs is the check a run makes before it reads what was learned,
// when proof is on: what no longer stands is set aside first, so a change
// of model takes effect without anybody running `kite proof check`.
func (a *Agent) checkProofs(ctx context.Context) {
	if !a.deps.Config.Proof.Enabled || a.proofsChecked {
		return
	}
	a.proofsChecked = true
	var now *proof.Env
	if env, err := ProofEnv(a.deps.Config, "", ""); err == nil {
		now = &env
	}
	_, changes, err := CheckProofs(ctx, a.deps.Store, a.deps.KiteDir, a.ws.Root, now)
	if err != nil {
		a.emit("warning", map[string]any{"message": "proof: " + err.Error()})
	}
	for _, c := range changes {
		a.emit("warning", map[string]any{"message": fmt.Sprintf("proof: %s is %s and not used: %s", c.Name, c.To, c.Why)})
	}
}
