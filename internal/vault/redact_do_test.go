package vault

import (
	"encoding/base64"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
)

// A secret that comes back hex-encoded, or inside a longer base64 text at
// any offset, is redacted like the plain value.
func TestRedactsHexAndShiftedBase64(t *testing.T) {
	secret := "sk-live-abcdef0123456789XYZ"
	r := NewRedactor(secret)
	cases := map[string]string{
		"hex":         hex.EncodeToString([]byte(secret)),
		"HEX":         strings.ToUpper(hex.EncodeToString([]byte(secret))),
		"percent":     percentAll(secret),
		"base64 at 0": base64.StdEncoding.EncodeToString([]byte(secret + "\n")),
		"base64 at 1": base64.StdEncoding.EncodeToString([]byte("x" + secret)),
		"base64 at 2": base64.StdEncoding.EncodeToString([]byte("ab" + secret + "tail")),
		"url base64":  base64.URLEncoding.EncodeToString([]byte("Authorization: Bearer " + secret)),
	}
	for name, enc := range cases {
		out := r.Redact("out: " + enc + " end")
		for k := 0; k < 3; k++ {
			if mid := base64Inner(base64.StdEncoding, secret, k); strings.Contains(out, mid) {
				t.Errorf("%s: base64 of the secret survived: %s", name, out)
			}
		}
		if strings.Contains(out, enc) {
			t.Errorf("%s: not redacted: %s", name, out)
		}
	}
}

// Provider keys do not stay in the environment of Kite's process, and are
// still found by the credentials resolver.
func TestProviderKeysLeaveTheEnvironment(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "ds-secret-value")
	cfg := config.Default()
	t.Cleanup(func() {
		held.Lock()
		held.m = map[string]string{}
		held.Unlock()
	})
	HoldProviderKeys(cfg)
	if v := os.Getenv("DEEPSEEK_API_KEY"); v != "" {
		t.Fatalf("the key is still in the environment: %q", v)
	}
	if k, src, ok := NewCredentials(cfg, nil).Key("deepseek"); !ok || k != "ds-secret-value" || src != "env:DEEPSEEK_API_KEY" {
		t.Fatalf("the held key is not used: %q %q %v", k, src, ok)
	}
	found := false
	for _, kv := range HeldEnv() {
		found = found || kv == "DEEPSEEK_API_KEY=ds-secret-value"
	}
	if !found {
		t.Fatal("kite serve started by kite app would not get the key")
	}
}
