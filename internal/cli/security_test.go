package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPlanSecurity(t *testing.T) {
	ws := t.TempDir()
	p, err := planSecurity(ws, "audit", "", "", "the secret handling")
	if err != nil {
		t.Fatal(err)
	}
	if p.Report != DefaultSecurityReport || len(p.Options.Invariants) != 1 || p.Options.Invariants[0] != "only_write:"+DefaultSecurityReport {
		t.Fatalf("the review is not limited to its report: %+v", p.Options.Invariants)
	}
	if !strings.Contains(p.Options.Instructions, "You are SecurityBot") || !strings.HasPrefix(p.Task, "Mode: AUDIT. Target: ") || !strings.Contains(p.Task, "Focus: the secret handling.") {
		t.Fatalf("prompt or task is wrong: %q", p.Task)
	}
	p, err = planSecurity(ws, "diff", "main..HEAD", filepath.Join(ws, "reports", "sec.md"), "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Report != "reports/sec.md" || !strings.Contains(p.Task, "Mode: DIFF.") || !strings.Contains(p.Task, "git range main..HEAD") {
		t.Fatalf("diff mode: report %q task %q", p.Report, p.Task)
	}
	if p, _ := planSecurity(ws, "threat-model", "", "", ""); p == nil || !strings.Contains(p.Task, "Mode: THREAT-MODEL.") {
		t.Fatal("threat-model mode is not passed on")
	}
	for name, bad := range map[string][4]string{
		"unknown mode":         {"pentest", "", "", ""},
		"diff without a range": {"diff", "", "", ""},
		"range without diff":   {"audit", "a..b", "", ""},
		"report outside":       {"audit", "", "../out.md", ""},
		"absolute outside":     {"audit", "", filepath.Join(t.TempDir(), "out.md"), ""},
	} {
		if _, err := planSecurity(ws, bad[0], bad[1], bad[2], bad[3]); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestDeepSecurityFansOutAndRefutes(t *testing.T) {
	plan, err := planSecurity(t.TempDir(), "audit", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var labels []string
	running, peak := 0, 0
	var refuteTask string
	pass := func(ctx context.Context, label, task string) (string, error) {
		mu.Lock()
		labels = append(labels, label)
		running++
		if running > peak {
			peak = running
		}
		mu.Unlock()
		defer func() { mu.Lock(); running--; mu.Unlock() }()
		switch {
		case label == "refutation":
			refuteTask = task
			return "F1: keep, high. F2: drop, the guard is in auth().", nil
		case strings.HasPrefix(label, "lens C"):
			return "", errors.New("model unavailable")
		}
		time.Sleep(30 * time.Millisecond) // long enough for the lenses to overlap
		return "finding from " + label, nil
	}
	task, err := deepSecurity(context.Background(), plan, pass)
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) != 5 || labels[4] != "refutation" {
		t.Fatalf("passes: %v", labels)
	}
	if peak < 2 {
		t.Errorf("the lenses ran one after another (peak %d at once)", peak)
	}
	for _, want := range []string{"finding from lens A", "finding from lens B", "finding from lens D", "Lens C", "model unavailable"} {
		if !strings.Contains(refuteTask, want) {
			t.Errorf("the refutation pass was not given %q", want)
		}
	}
	if !strings.HasPrefix(task, plan.Task) || !strings.Contains(task, "F2: drop, the guard is in auth().") || !strings.Contains(task, "finding from lens A") {
		t.Fatalf("the final task lacks the passes' output: %q", task)
	}
	// nothing to work from is an error, not an empty report
	if _, err := deepSecurity(context.Background(), plan, func(context.Context, string, string) (string, error) { return "", errors.New("down") }); err == nil {
		t.Fatal("a review with no lens output went ahead")
	}
}
