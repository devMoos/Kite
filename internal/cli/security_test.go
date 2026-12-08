package cli

import (
	"path/filepath"
	"strings"
	"testing"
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
