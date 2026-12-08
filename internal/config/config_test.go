package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsValidAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.DefaultMode = "smart"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := LoadFile(path)
	if err != nil || again.DefaultMode != "smart" || len(again.Models) != len(cfg.Models) {
		t.Fatalf("round trip: %v %+v", err, again.DefaultMode)
	}
	if err := os.WriteFile(path, []byte("default_mode: turbo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil {
		t.Fatal("invalid mode accepted")
	}
}

func TestDetectVerify(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	if v := DetectVerify(dir); len(v) != 2 || v[1] != "go test ./..." {
		t.Fatalf("go: %v", v)
	}
}
