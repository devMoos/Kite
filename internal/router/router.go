// Package router picks which model handles each step of a task.
//
// It combines the user's mode (fast, smart, max, cheap, local, auto), a
// classification of the task, the failure history of the run, the remaining
// budget and provider health into an ordered list of candidate models.
package router

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/config"
)

// Kind is a coarse task category.
type Kind string

// Task kinds.
const (
	KindChat     Kind = "chat"
	KindCode     Kind = "code"
	KindComplex  Kind = "complex"
	KindResearch Kind = "research"
)

// Class is the result of classifying a task.
type Class struct {
	Kind     Kind
	Critical bool
	Reason   string
}

var (
	reComplex    = regexp.MustCompile(`(?i)\b(refactor\w*|migrat\w*|architect\w*|redesign\w*|rewrite|across (the )?(code ?base|repo|project)|multi[- ]step|end[- ]to[- ]end|whole (project|repo|codebase)|all (files|modules|services)|implement (a |the )?(new )?(feature|system|module|service)|from scratch|security (audit|review)|performance|concurren\w*|race condition|deadlock)\b`)
	reCode       = regexp.MustCompile(`(?i)\b(fix\w*|bug\w*|error|exception|crash\w*|test\w*|implement\w*|add\w*|function|class|method|compile\w*|build|lint\w*|typecheck|code|endpoint|api|script|debug\w*|failing|stack ?trace|pull request|pr|commit|diff|patch|oprav\w*|pridaj|implementuj|chyb\w*)\b`)
	reResearch   = regexp.MustCompile(`(?i)\b(research|document\w*|docs|read (the|all)|summar\w*|compare|analy[sz]\w*|report|explain (the )?(codebase|architecture|project)|review)\b`)
	reChat       = regexp.MustCompile(`(?i)^(what|why|how|who|when|where|is|are|can|does|explain|define|classify|translate|rewrite|sumariz|zhrn|co |preco|ako )`)
	reImperative = regexp.MustCompile(`(?i)\b(fix|implement|add|create|write|change|update|remove|delete|rename|run|build|deploy|install|migrate|oprav|pridaj|vytvor|zmen|spusti)\b`)
	reCritical   = regexp.MustCompile(`(?i)\b(production|prod|critical|urgent|hotfix|outage|incident|security|vulnerab\w*|data loss|migration)\b`)
)

// Classify guesses the kind of task from its text.
func Classify(task string) Class {
	t := strings.TrimSpace(task)
	c := Class{Kind: KindCode, Reason: "default: coding task"}
	switch {
	case reComplex.MatchString(t) || len(t) > 1200:
		c.Kind, c.Reason = KindComplex, "multi-step or large-scope task"
	case reChat.MatchString(t) && len(t) < 300 && !reImperative.MatchString(t):
		c.Kind, c.Reason = KindChat, "short question or text task"
	case reCode.MatchString(t):
		c.Kind, c.Reason = KindCode, "code change or debugging"
	case reResearch.MatchString(t):
		c.Kind, c.Reason = KindResearch, "reading / research / documentation"
	}
	c.Critical = reCritical.MatchString(t)
	return c
}

// Input is everything the router considers for one step.
type Input struct {
	Mode     string
	Class    Class
	Failures int     // consecutive failed steps (tool errors, failed verification)
	Used     float64 // fraction of budget used, 0..1+
	// Pin forces a specific model alias (from --model); empty means route.
	Pin string
	// Sticky is the model that served this session's previous call. Staying on
	// it keeps the provider's prompt-prefix cache warm (cached input is billed
	// at a fraction of the normal rate), so it is preferred when it is still a
	// candidate of the chosen tier and healthy.
	Sticky string
}

// Decision is the router's answer.
type Decision struct {
	Tier       string
	Candidates []string // model aliases, best first
	Reason     string
}

// Primary is the first candidate.
func (d Decision) Primary() string {
	if len(d.Candidates) == 0 {
		return ""
	}
	return d.Candidates[0]
}

// Availability tells the router whether a provider can be used.
type Availability func(provider string) bool

// Router selects models.
type Router struct {
	cfg       *config.Config
	available Availability
	health    *Health
}

// New creates a router.
func New(cfg *config.Config, available Availability) *Router {
	return &Router{cfg: cfg, available: available, health: HealthFor(cfg)}
}

// HealthFor builds the circuit breaker a configuration asks for.
func HealthFor(cfg *config.Config) *Health {
	h := NewHealth(3, time.Minute)
	if cfg.Agent.SlowTTFTMs > 0 {
		h.SlowAfter = time.Duration(cfg.Agent.SlowTTFTMs) * time.Millisecond
	}
	return h
}

// UseHealth makes the router report to and read from a shared record, so what
// one run learns about a provider holds for the next.
func (r *Router) UseHealth(h *Health) {
	if h != nil {
		r.health = h
	}
}

// Health exposes the circuit breaker so callers can report outcomes.
func (r *Router) Health() *Health { return r.health }

var tierOrder = []string{"fast", "standard", "strong"}

func shift(tier string, by int) string {
	for i, t := range tierOrder {
		if t == tier {
			j := i + by
			if j < 0 {
				j = 0
			}
			if j >= len(tierOrder) {
				j = len(tierOrder) - 1
			}
			return tierOrder[j]
		}
	}
	return tier
}

// Route returns ordered candidates for the next model call.
func (r *Router) Route(in Input) (Decision, error) {
	if in.Pin != "" {
		m, ok := r.cfg.Models[in.Pin]
		if !ok {
			return Decision{}, fmt.Errorf("unknown model %q (see `kite models`)", in.Pin)
		}
		if !r.available(m.Provider) {
			return Decision{}, fmt.Errorf("model %q needs an API key for provider %q: run `kite auth set %s`", in.Pin, m.Provider, m.Provider)
		}
		return Decision{Tier: "pinned", Candidates: []string{in.Pin}, Reason: "model pinned by user"}, nil
	}

	mode := in.Mode
	if mode == "" {
		mode = r.cfg.DefaultMode
	}
	escalate := r.cfg.Agent.EscalateAfter
	if escalate <= 0 {
		escalate = 2
	}
	downgradeAt := r.cfg.Budget.DowngradeAt
	if downgradeAt <= 0 {
		downgradeAt = 0.8
	}

	var tier, reason string
	switch mode {
	case "fast":
		tier, reason = "fast", "mode fast: cheapest and quickest model"
	case "max":
		tier, reason = "strong", "mode max: strongest available model"
	case "local":
		tier, reason = "local", "mode local: local models only"
	case "cheap":
		tier, reason = "fast", "mode cheap: lowest tier, hard budget"
	case "smart":
		tier, reason = "standard", "mode smart: Flash by default"
		if in.Class.Kind == KindComplex {
			tier, reason = "strong", "mode smart: complex task needs a stronger model"
		}
		if in.Failures >= escalate {
			tier, reason = "strong", fmt.Sprintf("mode smart: %d consecutive failures, escalating", in.Failures)
		}
	case "auto":
		switch in.Class.Kind {
		case KindChat:
			tier, reason = "fast", "auto: short question"
		case KindResearch:
			tier, reason = "long", "auto: long-context research"
		case KindComplex:
			tier, reason = "strong", "auto: complex multi-step task"
		default:
			tier, reason = "standard", "auto: coding task, verified with tools"
		}
		if in.Class.Critical && tier != "strong" {
			tier, reason = "strong", "auto: critical/production task"
		}
		if in.Failures >= escalate && tier != "strong" {
			tier, reason = "strong", fmt.Sprintf("auto: %d consecutive failures, escalating", in.Failures)
		}
	default:
		return Decision{}, fmt.Errorf("unknown mode %q (use one of %v)", mode, config.Modes)
	}

	// Budget pressure: drop a tier instead of retrying expensively.
	if mode != "local" && in.Used >= downgradeAt {
		if tier == "long" {
			tier = "fast"
		} else if t := shift(tier, -1); t != tier {
			tier = t
		}
		reason += fmt.Sprintf("; budget %.0f%% used, downgraded to %s", in.Used*100, tier)
	}

	cands := r.candidates(tier)
	if len(cands) == 0 && mode != "local" {
		// Fall through to any other configured tier so a missing key never strands the user.
		for _, t := range []string{"standard", "fast", "strong", "long"} {
			if t == tier {
				continue
			}
			if c := r.candidates(t); len(c) > 0 {
				reason += fmt.Sprintf("; no model available in tier %s, using %s", tier, t)
				tier, cands = t, c
				break
			}
		}
	}
	if len(cands) == 0 {
		return Decision{}, r.noModelError(tier)
	}
	if in.Sticky != "" && len(cands) > 1 && cands[0] != in.Sticky {
		for i, c := range cands {
			if c == in.Sticky && r.health.OK(r.cfg.Models[c].Provider) && !r.health.Slow(r.cfg.Models[c].Provider) {
				cands = append([]string{c}, append(append([]string(nil), cands[:i]...), cands[i+1:]...)...)
				reason += fmt.Sprintf("; cache affinity: staying on %s", c)
				break
			}
		}
	}
	// Mode cheap never escalates past fast, other modes keep a fallback chain.
	return Decision{Tier: tier, Candidates: cands, Reason: reason}, nil
}

func (r *Router) candidates(tier string) []string {
	var out, slow, unhealthy []string
	for _, name := range r.cfg.Tiers[tier] {
		m, ok := r.cfg.Models[name]
		if !ok || !r.available(m.Provider) {
			continue
		}
		switch {
		case !r.health.OK(m.Provider):
			unhealthy = append(unhealthy, name)
		case r.health.Slow(m.Provider):
			slow = append(slow, name)
		default:
			out = append(out, name)
		}
	}
	// Slow providers (p95 time-to-first-token over the limit) come after fast
	// ones; unhealthy providers are tried last rather than dropped.
	return append(append(out, slow...), unhealthy...)
}

func (r *Router) noModelError(tier string) error {
	providers := map[string]bool{}
	for _, name := range r.cfg.Tiers[tier] {
		if m, ok := r.cfg.Models[name]; ok {
			providers[m.Provider] = true
		}
	}
	var list []string
	for p := range providers {
		list = append(list, p)
	}
	if tier == "local" {
		return fmt.Errorf("no local model reachable: start Ollama or vLLM, or edit tiers.local in config")
	}
	return fmt.Errorf("no model available for tier %q: add an API key, e.g. `kite auth set deepseek` (providers in this tier: %s)", tier, strings.Join(list, ", "))
}

// Health is a per-provider circuit breaker.
type Health struct {
	// SlowAfter marks a provider slow when its p95 time-to-first-token exceeds it.
	SlowAfter time.Duration

	mu        sync.Mutex
	latency   map[string][]time.Duration
	threshold int
	cooldown  time.Duration
	fails     map[string]int
	openUntil map[string]time.Time
	now       func() time.Time
}

// NewHealth creates a breaker that opens after threshold consecutive failures.
func NewHealth(threshold int, cooldown time.Duration) *Health {
	return &Health{threshold: threshold, cooldown: cooldown, fails: map[string]int{}, openUntil: map[string]time.Time{},
		latency: map[string][]time.Duration{}, now: time.Now, SlowAfter: 20 * time.Second}
}

// OK reports whether a provider is currently considered healthy.
func (h *Health) OK(provider string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now().After(h.openUntil[provider])
}

// Success resets a provider's failure count.
func (h *Health) Success(provider string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fails[provider] = 0
	delete(h.openUntil, provider)
}

// Failure records an error; after threshold errors the provider is skipped for cooldown.
func (h *Health) Failure(provider string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fails[provider]++
	if h.fails[provider] >= h.threshold {
		h.openUntil[provider] = h.now().Add(h.cooldown)
		h.fails[provider] = 0
	}
}

const latencySamples = 50

// Observe records a provider's time-to-first-token (the last 50 samples are kept).
func (h *Health) Observe(provider string, ttft time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := append(h.latency[provider], ttft)
	if len(l) > latencySamples {
		l = l[len(l)-latencySamples:]
	}
	h.latency[provider] = l
}

// P95 returns the 95th percentile time-to-first-token and the sample count.
func (h *Health) P95(provider string) (time.Duration, int) {
	h.mu.Lock()
	l := append([]time.Duration(nil), h.latency[provider]...)
	h.mu.Unlock()
	if len(l) == 0 {
		return 0, 0
	}
	sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
	idx := (len(l)*95+99)/100 - 1
	return l[idx], len(l)
}

// Slow reports whether a provider's p95 latency is over SlowAfter (needs 5+ samples).
func (h *Health) Slow(provider string) bool {
	if h.SlowAfter <= 0 {
		return false
	}
	p, n := h.P95(provider)
	return n >= 5 && p > h.SlowAfter
}
