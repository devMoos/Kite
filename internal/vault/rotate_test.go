package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotate(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir)
	if _, err := v.Rotate(""); err == nil {
		t.Fatal("an empty vault was rotated")
	}
	if err := v.Set("api_token", "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	space := v.Space("connections")
	if err := space.Set("github", `{"token":"gh"}`); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	oldKey, oldSecrets, oldSpace := read(keyFile), read(secretsFile), read("connections.enc")

	n, err := v.Rotate("")
	if err != nil || n != 2 {
		t.Fatalf("rotate: %d %v", n, err)
	}
	if bytes.Equal(oldKey, read(keyFile)) || bytes.Equal(oldSecrets, read(secretsFile)) || bytes.Equal(oldSpace, read("connections.enc")) {
		t.Fatal("a file is the same after the rotation")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.old")); len(left) != 0 {
		t.Fatalf("old files were left behind: %v", left)
	}
	// a fresh process reads everything with the new key
	v2 := Open(dir)
	if got, ok, err := v2.Get("api_token"); err != nil || !ok || got != "s3cret-value" {
		t.Fatalf("secret after rotation: %q %v %v", got, ok, err)
	}
	if got, ok, err := v2.Space("connections").Get("github"); err != nil || !ok || got != `{"token":"gh"}` {
		t.Fatalf("space after rotation: %q %v %v", got, ok, err)
	}
	// the old key no longer opens the new file
	if err := os.WriteFile(filepath.Join(dir, keyFile), oldKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(dir).Get("api_token"); err == nil {
		t.Fatal("the old key still decrypts the vault")
	}
}

func TestRotateWithPassphraseAndLeftovers(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir)
	if err := v.Set("a", "one"); err != nil {
		t.Fatal(err)
	}
	if err := v.SetPassphrase("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir).Rotate("wrong passphrase"); err == nil {
		t.Fatal("rotated with a wrong passphrase")
	}
	if n, err := Open(dir).Rotate("correct horse"); err != nil || n != 1 {
		t.Fatalf("rotate a locked vault: %d %v", n, err)
	}
	v2 := Open(dir)
	if !v2.Locked() {
		t.Fatal("the passphrase was lost in the rotation")
	}
	if _, _, err := v2.Get("a"); err == nil {
		t.Fatal("the rotated vault opens without the passphrase")
	}
	if err := v2.Unlock("correct horse"); err != nil {
		t.Fatal(err)
	}
	if got, _, err := v2.Get("a"); err != nil || got != "one" {
		t.Fatalf("secret after rotation: %q %v", got, err)
	}

	// leftovers of an interrupted rotation stop the next one, with the way back
	if err := os.WriteFile(filepath.Join(dir, keyFile+".old"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := v2.Rotate("correct horse"); err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("rotation over leftovers: %v", err)
	}
	_ = os.Remove(filepath.Join(dir, keyFile+".old"))

	// a store that does not decrypt stops the rotation before anything changes
	before, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if err := os.WriteFile(filepath.Join(dir, "hooks.enc"), bytes.Repeat([]byte{7}, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := v2.Rotate("correct horse"); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("rotation with a broken store: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if !bytes.Equal(before, after) {
		t.Fatal("the key changed although the rotation failed")
	}
}
