package vault

import (
	"bytes"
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

func TestPassphraseLockAndExport(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir)
	if err := v.Set("github_token", "ghp_abcdef123456"); err != nil {
		t.Fatal(err)
	}
	if v.Locked() {
		t.Fatal("a new vault is not locked")
	}
	if err := v.SetPassphrase("", "short"); err == nil {
		t.Fatal("a short passphrase was accepted")
	}
	if err := v.SetPassphrase("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	// another process: locked until the passphrase is given
	w := Open(dir)
	if !w.Locked() || w.Unlocked() {
		t.Fatal("the vault should be locked for a new process")
	}
	if _, _, err := w.Get("github_token"); err != ErrLocked {
		t.Fatalf("want ErrLocked, got %v", err)
	}
	if err := w.Unlock("wrong horse"); err != ErrPassphrase {
		t.Fatalf("want ErrPassphrase, got %v", err)
	}
	if err := w.Unlock("correct horse"); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := w.Get("github_token"); err != nil || !ok || got != "ghp_abcdef123456" {
		t.Fatalf("after unlock: %q %v %v", got, ok, err)
	}
	w.Forget()
	if _, _, err := w.Get("github_token"); err != ErrLocked {
		t.Fatalf("after forget: %v", err)
	}
	t.Setenv("KITE_PASSPHRASE", "correct horse")
	if _, ok, err := Open(dir).Get("github_token"); err != nil || !ok {
		t.Fatalf("KITE_PASSPHRASE: %v", err)
	}
	t.Setenv("KITE_PASSPHRASE", "")

	// export, then import into an empty vault
	blob, err := w2(t, dir).Export("backup pass")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte("ghp_abcdef123456")) {
		t.Fatal("the export holds the secret in the clear")
	}
	other := Open(t.TempDir())
	if _, err := other.Import(blob, "nope nope", false); err != ErrPassphrase {
		t.Fatalf("import with a wrong passphrase: %v", err)
	}
	if n, err := other.Import(blob, "backup pass", false); err != nil || n != 1 {
		t.Fatalf("import: %d %v", n, err)
	}
	if got, _, _ := other.Get("github_token"); got != "ghp_abcdef123456" {
		t.Fatalf("imported value %q", got)
	}

	// removing the passphrase opens the vault again
	if err := w2(t, dir).SetPassphrase("correct horse", ""); err != nil {
		t.Fatal(err)
	}
	if Open(dir).Locked() {
		t.Fatal("still locked after removing the passphrase")
	}
}

func w2(t *testing.T, dir string) *Vault {
	t.Helper()
	v := Open(dir)
	if err := v.Unlock("correct horse"); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRedactorHandlesMultiLineSecretsAndCuts(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\nq8Zx0pLr3vN2yT6uW9eKc1aB5dF7gH9jK1mN3oP5qR7sT9uV1wX\n-----END PRIVATE KEY-----\n"
	r := NewRedactor(pem, "tok-ABCDEFGHIJKLMNOP")
	// one line of the key, printed alone or re-indented, is still hidden
	out := r.Redact("    q8Zx0pLr3vN2yT6uW9eKc1aB5dF7gH9jK1mN3oP5qR7sT9uV1wX\n")
	if strings.Contains(out, "q8Zx0pLr3vN2yT6uW9eK") {
		t.Fatalf("a single line of a multi-line secret leaked: %q", out)
	}
	// output cut in the middle of a secret: neither half survives
	head, tail := r.TrimPartial("log line\nvalue=tok-ABCDEFG", "LMNOP\nnext line")
	if strings.Contains(head, "tok-") || strings.Contains(tail, "LMNOP") {
		t.Fatalf("partial secret left at the cut: %q | %q", head, tail)
	}
	if !strings.Contains(head, "log line") || !strings.Contains(tail, "next line") {
		t.Fatalf("too much removed: %q | %q", head, tail)
	}
	// text that only looks a little alike is kept
	if h, tl := r.TrimPartial("total", "kept"); h != "total" || tl != "kept" {
		t.Fatalf("unrelated text trimmed: %q %q", h, tl)
	}
}
