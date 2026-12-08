package router

import (
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/config"
)

func TestClassify(t *testing.T) {
	cases := map[string]Kind{
		"what does this function return?":                     KindChat,
		"fix the bug in login and run the tests":              KindCode,
		"refactor the auth module across the codebase":        KindComplex,
		"summarize the documentation of the payments service": KindResearch,
	}
	for task, want := range cases {
		if got := Classify(task).Kind; got != want {
			t.Errorf("%q: got %s want %s", task, got, want)
		}
	}
	if !Classify("hotfix the production outage").Critical {
		t.Error("expected critical")
	}
}

func TestRoute(t *testing.T) {
	cfg := config.Default()
	have := map[string]bool{"deepseek": true, "kimi": true}
	r := New(cfg, func(p string) bool { return have[p] })

	d, err := r.Route(Input{Mode: "auto", Class: Class{Kind: KindCode}})
	if err != nil || d.Primary() != "deepseek-flash" {
		t.Fatalf("code task: %v %v", d, err)
	}
	d, _ = r.Route(Input{Mode: "auto", Class: Class{Kind: KindComplex}})
	if d.Primary() != "deepseek-pro" || d.Candidates[1] != "kimi" {
		t.Fatalf("complex task: %+v", d)
	}
	d, _ = r.Route(Input{Mode: "smart", Class: Class{Kind: KindCode}, Failures: 2})
	if d.Tier != "strong" {
		t.Fatalf("escalation: %+v", d)
	}
	d, _ = r.Route(Input{Mode: "max", Class: Class{Kind: KindChat}, Used: 0.9})
	if d.Tier != "standard" {
		t.Fatalf("budget downgrade: %+v", d)
	}
	if _, err := r.Route(Input{Mode: "nope"}); err == nil {
		t.Fatal("expected error for unknown mode")
	}
	if _, err := r.Route(Input{Pin: "qwen-coder"}); err == nil {
		t.Fatal("pinned model without key must fail")
	}

	// circuit breaker moves an unhealthy provider to the end
	for i := 0; i < 3; i++ {
		r.Health().Failure("deepseek")
	}
	d, _ = r.Route(Input{Mode: "max", Class: Class{Kind: KindComplex}})
	if d.Primary() != "kimi" {
		t.Fatalf("unhealthy provider should be tried last: %+v", d)
	}

	none := New(cfg, func(string) bool { return false })
	if _, err := none.Route(Input{Mode: "auto", Class: Class{Kind: KindCode}}); err == nil {
		t.Fatal("expected no-model error")
	}
}

func TestCacheAffinityAndLatency(t *testing.T) {
	cfg := config.Default()
	r := New(cfg, func(string) bool { return true })
	d, err := r.Route(Input{Mode: "fast", Class: Classify("what is a goroutine?"), Sticky: "qwen-flash"})
	if err != nil || d.Primary() != "qwen-flash" || !strings.Contains(d.Reason, "cache affinity") {
		t.Fatalf("sticky model not preferred: %+v %v", d, err)
	}
	// a slow provider is demoted behind fast ones and loses affinity
	for i := 0; i < 6; i++ {
		r.Health().Observe("qwen", 40*time.Second)
	}
	d, _ = r.Route(Input{Mode: "fast", Class: Classify("what is a goroutine?"), Sticky: "qwen-flash"})
	if d.Primary() == "qwen-flash" || d.Candidates[len(d.Candidates)-1] != "qwen-flash" {
		t.Fatalf("slow provider not demoted: %+v", d)
	}
	if p, n := r.Health().P95("qwen"); n != 6 || p != 40*time.Second {
		t.Fatalf("p95 %v n=%d", p, n)
	}
}
