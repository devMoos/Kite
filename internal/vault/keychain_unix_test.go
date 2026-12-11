//go:build !windows

package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A vault moved under the keychain keeps its secrets, cannot be read from a
// copy of the directory alone, survives a key rotation, and can be moved back.
func TestVaultUnderKeychain(t *testing.T) {
	m := withKeychain(t)
	dir := t.TempDir()
	v := Open(dir)
	if err := v.Set("token", "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	plain, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if err := v.UseKeychain(true); err != nil {
		t.Fatal(err)
	}
	onDisk, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if !v.InKeychain() || bytes.Contains(onDisk, plain) || len(m.items) != 1 {
		t.Fatalf("master.key still holds the key, or the keychain has %d items", len(m.items))
	}
	if got, ok, err := Open(dir).Get("token"); err != nil || !ok || got != "s3cret-value" {
		t.Fatalf("read under the keychain: %q %v %v", got, ok, err)
	}
	// a copy of the directory on a machine without the item is of no use
	saved := m.items
	m.items = map[string][]byte{}
	if _, _, err := Open(dir).Get("token"); err == nil {
		t.Error("the vault opened without the keychain item")
	}
	m.items = saved
	// a rotation writes master.key again: it must stay under the keychain
	if _, err := v.Rotate(""); err != nil {
		t.Fatal(err)
	}
	if !v.InKeychain() {
		t.Error("after a rotation the master key is back in the file")
	}
	if got, _, err := Open(dir).Get("token"); err != nil || got != "s3cret-value" {
		t.Fatalf("read after rotation: %q %v", got, err)
	}
	// a passphrase goes on top and comes off again
	if err := v.SetPassphrase("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if err := v.UseKeychain(false); err == nil {
		t.Error("the keychain was changed under a passphrase")
	}
	if err := v.SetPassphrase("correct horse", ""); err != nil {
		t.Fatal(err)
	}
	// and back
	if err := v.UseKeychain(false); err != nil {
		t.Fatal(err)
	}
	if v.InKeychain() || len(m.items) != 0 {
		t.Errorf("after turning it off: in keychain %v, %d items left", v.InKeychain(), len(m.items))
	}
	if got, _, err := Open(dir).Get("token"); err != nil || got != "s3cret-value" {
		t.Fatalf("read after turning it off: %q %v", got, err)
	}
}
