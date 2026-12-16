package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
)

// Prediction is the world model's forecast of an action's outcome.
type Prediction struct {
	Outcome     string  `json:"predicted_outcome"`
	Risk        string  `json:"risk"`       // low, medium, high
	Confidence  float64 `json:"confidence"` // 0..1
	Reversible  bool    `json:"reversible"`
	Alternative string  `json:"safer_alternative,omitempty"`
}

// minForesightConfidence filters low-confidence predictions (selective foresight).
const minForesightConfidence = 0.6

// Blocks reports whether the prediction is confident enough that the action is harmful.
func (p *Prediction) Blocks() bool {
	return p != nil && p.Risk == "high" && p.Confidence >= minForesightConfidence && !p.Reversible
}

// shouldForesee decides when the (paid) world-model call is worth it.
func (a *Agent) shouldForesee(act policy.Action, v policy.Verdict) bool {
	if a.opts.Subagent || a.foresightMode == "off" || v.Decision == policy.Deny {
		return false
	}
	switch act.Kind {
	case policy.KindRead, policy.KindMeta:
		return false
	}
	if a.foresightMode == "all" {
		return true
	}
	// risky: anything the policy wants a human for, plus every exec/plugin call in a critical task
	if v.Decision == policy.Ask {
		return true
	}
	return a.spec != nil && a.spec.Critical && (act.Kind == policy.KindExec || act.Kind == policy.KindPlugin)
}

const foresightPrompt = `You are the world model of a coding agent. Before an action runs, predict what will happen.
Respond with ONE JSON object only:
{"predicted_outcome": string (one sentence), "risk": "low"|"medium"|"high", "confidence": number 0..1,
 "reversible": boolean, "safer_alternative": string (empty if none)}
"high" risk means likely data loss, leaked secrets, broken environment outside the project, or irreversible external effects.`

// failsClosed reports whether a missing prediction must stop for a person: in
// a critical task an action nobody could forecast does not run on its own.
func (a *Agent) failsClosed() bool { return a.spec != nil && a.spec.Critical }

// foresightTokens is the room a prediction gets. A prediction cut off in the
// middle cannot be read, and in a critical task that stops for a person, so
// the room is generous: a long command makes for a long sentence.
const foresightTokens = 700

// foresee asks a cheap model to simulate the action. It returns nil when the
// model failed or answered with nothing usable.
func (a *Agent) foresee(ctx context.Context, act policy.Action) *Prediction {
	var plan []string
	for _, s := range a.env.Plan.Open() {
		plan = append(plan, s.Title)
	}
	goal := ""
	if a.spec != nil {
		goal = a.spec.Goal
	}
	desc, _ := json.Marshal(act)
	user := fmt.Sprintf("Task goal: %s\nOpen plan steps: %s\nWorkspace: %s\nProposed action: %s", goal, strings.Join(plan, "; "), a.ws.Root, desc)
	out, err := a.auxCall(ctx, "foresight", []llm.Message{{Role: "system", Content: foresightPrompt}, {Role: "user", Content: user}}, foresightTokens)
	if err != nil {
		a.emit("foresight", map[string]any{"action": act.Summary, "failed": err.Error()})
		return nil
	}
	var p Prediction
	if err := decodeJSONObject(out, &p); err != nil {
		a.emit("foresight", map[string]any{"action": act.Summary, "failed": "unreadable prediction: " + err.Error()})
		return nil
	}
	p.Risk = strings.ToLower(strings.TrimSpace(p.Risk))
	switch p.Risk {
	case "low", "medium", "high":
	default:
		a.emit("foresight", map[string]any{"action": act.Summary, "failed": "the prediction names no risk level"})
		return nil
	}
	if p.Confidence < 0 || p.Confidence > 1 {
		p.Confidence = 0
	}
	a.emit("foresight", map[string]any{"action": act.Summary, "prediction": p, "filtered": p.Confidence < minForesightConfidence})
	if p.Confidence < minForesightConfidence {
		return &Prediction{Outcome: p.Outcome + " (low confidence, ignored)", Risk: "unknown", Confidence: p.Confidence, Reversible: true}
	}
	return &p
}
