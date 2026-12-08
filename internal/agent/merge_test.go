package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// Two sessions asking the identical question at the same time cause one
// provider request; the second is answered from the first and is not billed.
func TestIdenticalInflightRequestsAreMerged(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string { return `{"answer": 42}` }}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(150 * time.Millisecond) // keep the first request in flight
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	sinks := []*recordingSink{{}, {}}
	var agents []*Agent
	for i := range 2 {
		a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sinks[i].add}, t.TempDir(), "read-only", Options{Mode: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		agents = append(agents, a)
	}
	before := MergedRequests()
	msgs := []llm.Message{{Role: "system", Content: "Answer as JSON."}, {Role: "user", Content: "What is six times seven?"}}
	outs := make([]string, 2)
	var wg sync.WaitGroup
	for i, a := range agents {
		wg.Add(1)
		go func(i int, a *Agent) {
			defer wg.Done()
			if i == 1 {
				time.Sleep(30 * time.Millisecond) // arrive while the first is in flight
			}
			outs[i], _ = a.auxCall(ctx, "test", msgs, 50)
		}(i, a)
	}
	wg.Wait()
	if hits.Load() != 1 {
		t.Fatalf("provider saw %d requests, want 1", hits.Load())
	}
	if outs[0] != outs[1] || outs[0] == "" {
		t.Fatalf("answers differ: %q vs %q", outs[0], outs[1])
	}
	if MergedRequests()-before != 1 {
		t.Fatalf("merged counter %d", MergedRequests()-before)
	}
	billed := 0
	for _, s := range sinks {
		for _, e := range s.events {
			if e.Type == "usage" {
				if m, _ := e.Data["merged"].(bool); !m {
					billed++
				}
			}
		}
	}
	if billed != 1 {
		t.Fatalf("billed usage events: %d, want 1", billed)
	}
}

func TestOffPeakWait(t *testing.T) {
	cfg := config.Default()
	cfg.Models = map[string]config.Model{
		"a": {Price: config.Price{Input: 1, OffPeak: &config.PriceWindow{StartUTC: "16:30", EndUTC: "00:30", Input: 0.5}}},
		"b": {Price: config.Price{Input: 1, OffPeak: &config.PriceWindow{StartUTC: "02:00", EndUTC: "06:00", Input: 0.5}}},
		"c": {Price: config.Price{Input: 1}},
	}
	at := func(hh, mm int) time.Time { return time.Date(2026, 12, 8, hh, mm, 0, 0, time.UTC) }
	if w, m, ok := OffPeakWait(cfg, []string{"a", "b", "c"}, at(12, 0)); !ok || m != "a" || w != 4*time.Hour+30*time.Minute {
		t.Fatalf("noon: %v %s %v", w, m, ok)
	}
	if w, _, ok := OffPeakWait(cfg, []string{"a", "b"}, at(23, 0)); !ok || w != 0 {
		t.Fatalf("inside a window that wraps midnight: %v %v", w, ok)
	}
	if w, m, ok := OffPeakWait(cfg, []string{"b"}, at(7, 0)); !ok || m != "b" || w != 19*time.Hour {
		t.Fatalf("next day: %v %s %v", w, m, ok)
	}
	if _, _, ok := OffPeakWait(cfg, []string{"c"}, at(7, 0)); ok {
		t.Fatal("model without a window cannot defer")
	}
}

func TestOffPeakRunIsDeferredAndCancellable(t *testing.T) {
	fake := &fakeProvider{script: func(n int, req llm.Request) (string, []llm.ToolCall) { return "hi", nil }, aux: func(string, llm.Request) string { return "{}" }}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := testConfig(srv.URL)
	m := cfg.Models["fake"]
	now := time.Now().UTC()
	start := now.Add(2 * time.Hour)
	m.Price.OffPeak = &config.PriceWindow{StartUTC: start.Format("15:04"), EndUTC: start.Add(time.Hour).Format("15:04"), Input: 0.5}
	cfg.Models["fake"] = m
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	ctx, cancel := context.WithCancel(context.Background())
	a, err := New(ctx, Deps{Config: cfg, Store: st, Sink: sink.add}, t.TempDir(), "read-only", Options{Mode: "auto", OffPeak: true})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for sink.types()["deferred"] == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	res, err := a.Run(ctx, "say hi")
	if err == nil || res.State != StateCancelled {
		t.Fatalf("want a cancelled deferred run, got %v %v", res.State, err)
	}
	fake.mu.Lock()
	n := fake.main
	fake.mu.Unlock()
	if n != 0 {
		t.Fatalf("model was called %d times before the window opened", n)
	}
}

// Token prediction: a prompt predicted not to fit the first candidate goes to
// the next one without a failed request, and the prediction is calibrated
// from the provider's real usage numbers.
func TestTokenPredictionSkipsModelThatCannotFit(t *testing.T) {
	fake := &fakeProvider{script: func(n int, req llm.Request) (string, []llm.ToolCall) { return "ok " + req.Model, nil }, aux: func(string, llm.Request) string { return "{}" }}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := testConfig(srv.URL)
	cfg.Models["tiny"] = config.Model{Provider: "fake", ID: "tiny-1", ContextWindow: 300, MaxOutput: 100, Price: config.Price{Input: 1, Output: 1}}
	for tier := range cfg.Tiers {
		cfg.Tiers[tier] = []string{"tiny", "fake"}
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: cfg, Store: st, Sink: sink.add}, t.TempDir(), "read-only", Options{Mode: "auto", NoCompile: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "what is this project?")
	if err != nil || res.Final != "ok fake-1" {
		t.Fatalf("final %q err %v", res.Final, err)
	}
	if sink.types()["model_error"] != 0 {
		t.Fatal("the oversized prompt was sent to the small model")
	}
	req := llm.Request{Messages: []llm.Message{{Role: "user", Content: strings.Repeat("x", 4000)}}}
	before := a.predictPromptTokens("fake", req)
	a.calibrateTokens("fake", before, llm.Usage{PromptTokens: before * 2})
	if after := a.predictPromptTokens("fake", req); after <= before {
		t.Fatalf("prediction not calibrated upward: %d → %d", before, after)
	}
}
