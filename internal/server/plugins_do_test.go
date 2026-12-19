package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/store"
)

// One broken manifest is reported in errors; the apps that are fine are
// still listed.
func TestBrokenManifestIsReportedNotFatal(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	plugins := mcp.PluginDir(dir)
	_ = os.MkdirAll(plugins, 0o755)
	_ = os.WriteFile(filepath.Join(plugins, "good.yaml"), []byte("name: good\nversion: \"1\"\ncommand: good-server\nenabled: true\n"), 0o644)
	_ = os.WriteFile(filepath.Join(plugins, "bad.yaml"), []byte("name: [this is not\n"), 0o644)
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: dir})
	code, got := setupCall(t, s.plugins, "GET", "/plugins", "", false)
	if code != 200 {
		t.Fatalf("one broken manifest failed the list: %d %v", code, got)
	}
	installed, _ := got["installed"].([]any)
	problems, _ := got["errors"].([]any)
	if len(installed) != 1 || len(problems) != 1 {
		t.Fatalf("installed %v, errors %v", installed, problems)
	}
}
