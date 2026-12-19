package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/sandbox"
)

// A manifest cannot switch off its own isolation: isolation: none runs only
// when the user's own configuration allows it.
func TestUnisolatedManifestNeedsUserConfig(t *testing.T) {
	ws := &sandbox.Workspace{Root: t.TempDir()}
	man := &Manifest{Name: "open", Version: "1", Command: "true", Enabled: true, Isolation: "none"}
	iso := &Isolation{Mode: sandbox.IsolationAuto, Hidden: []string{t.TempDir()}}
	mgr := StartBackgroundIn(iso, []*Manifest{man}, ws, func(string) (string, bool) { return "", false }, 10*time.Second, nil)
	defer mgr.Close()
	mgr.WaitReady(15 * time.Second)
	if len(mgr.Errors) != 1 || !strings.Contains(mgr.Errors[0], "allow_unisolated") {
		t.Fatalf("an unisolated manifest started without the user's consent: %v", mgr.Errors)
	}
}
