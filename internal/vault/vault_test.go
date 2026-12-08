package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
)

func TestVaultRoundTrip(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir)
	if err := v.Set("provider.deepseek", "sk-secret-123456"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "secrets.enc"))
	if strings.Contains(string(raw), "sk-secret") {
		t.Fatal("secret stored in plaintext")
	}
	got, ok, err := Open(dir).Get("provider.deepseek")
	if err != nil || !ok || got != "sk-secret-123456" {
		t.Fatalf("get: %q %v %v", got, ok, err)
	}
	if err := v.Set("../bad", "x"); err == nil {
		t.Fatal("invalid name accepted")
	}
	names, _ := v.Names()
	if len(names) != 1 {
		t.Fatalf("names %v", names)
	}
	if ok, _ := v.Delete("provider.deepseek"); !ok {
		t.Fatal("delete")
	}
	r := NewRedactor("sk-secret-123456", "abc")
	if r.Redact("key=sk-secret-123456 abc") != "key=[REDACTED] abc" {
		t.Fatal("redaction")
	}
}

func TestCredentialsEnvFirst(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	v := Open(dir)
	_ = v.Set(ProviderSecret("deepseek"), "from-vault-key")
	c := NewCredentials(cfg, v)
	if k, src, ok := c.Key("deepseek"); !ok || k != "from-vault-key" || src != "vault" {
		t.Fatalf("vault: %q %q", k, src)
	}
	t.Setenv("KITE_DEEPSEEK_API_KEY", "from-env-key")
	if k, src, _ := c.Key("deepseek"); k != "from-env-key" || !strings.HasPrefix(src, "env:") {
		t.Fatalf("env: %q %q", k, src)
	}
	if !c.Has("ollama") || c.Has("qwen") {
		t.Fatal("availability")
	}
}
