package mcp

import (
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/sandbox"
)

func TestAppsCanRunInAMachineOfTheirOwn(t *testing.T) {
	cfg := config.Default()
	cfg.Sandbox.Isolation = "container"
	if got := cfg.PluginIsolation(); got != "auto" {
		t.Fatalf("apps beside container sessions: %q, want auto", got)
	}
	cfg.Plugins.Isolation = "container"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.PluginIsolation(); got != "container" {
		t.Fatalf("plugins.isolation container: %q", got)
	}
	ws, err := sandbox.NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{iso: &Isolation{Mode: cfg.PluginIsolation()}}
	a, b := m.executor(&Manifest{Name: "files"}, ws), m.executor(&Manifest{Name: "web"}, ws)
	if a.Isolation != sandbox.IsolationContainer || a.Box != "app-files" || b.Box != "app-web" {
		t.Fatalf("each app in its own machine: %+v %+v", a, b)
	}
	cfg.Plugins.Isolation = "vm"
	if cfg.Validate() == nil {
		t.Fatal("plugins.isolation vm was accepted")
	}
}
