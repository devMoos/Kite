package cost

import (
	"math"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/llm"
)

func TestCompute(t *testing.T) {
	p := config.Price{Input: 1, CachedInput: 0.1, Output: 2, OffPeak: &config.PriceWindow{StartUTC: "16:30", EndUTC: "00:30", Input: 0.5, CachedInput: 0.05, Output: 1}}
	u := llm.Usage{PromptTokens: 1_000_000, CachedTokens: 400_000, CompletionTokens: 500_000}
	peak := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if got := Compute(p, u, peak); math.Abs(got-(0.6+0.04+1.0)) > 1e-9 {
		t.Errorf("peak cost %v", got)
	}
	off := time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)
	if got := Compute(p, u, off); math.Abs(got-(0.3+0.02+0.5)) > 1e-9 {
		t.Errorf("off-peak cost %v", got)
	}
	if !InWindow(time.Date(2026, 1, 1, 0, 15, 0, 0, time.UTC), "16:30", "00:30") || InWindow(time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), "16:30", "00:30") {
		t.Error("window wrap")
	}
}

func TestBudget(t *testing.T) {
	b := Budget{TaskLimit: 1, DailyLimit: 5, SpentToday: 4.5}
	b.Add(0.4)
	if over, _ := b.Exceeded(); over {
		t.Fatal("not yet over")
	}
	if f := b.UsedFraction(); math.Abs(f-0.98) > 1e-9 {
		t.Errorf("fraction %v", f)
	}
	b.Add(0.2)
	if over, why := b.Exceeded(); !over || why == "" {
		t.Fatal("expected over budget")
	}
}
