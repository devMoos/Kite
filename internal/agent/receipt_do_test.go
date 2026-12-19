package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/vault"
)

// The receipt key moves from the file beside the database into the vault,
// and stays the same key.
func TestReceiptKeyMovesIntoTheVault(t *testing.T) {
	dir := t.TempDir()
	old, err := ReceiptKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.Open(dir)
	if _, err := v.DeriveKey("test"); err != nil { // makes the master key
		t.Fatal(err)
	}
	moved, err := ReceiptKeyIn(v, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !moved.Equal(old) {
		t.Fatal("the key changed when it moved")
	}
	if _, err := os.Stat(filepath.Join(dir, "receipt.key")); !os.IsNotExist(err) {
		t.Fatalf("receipt.key is still beside the database: %v", err)
	}
	again, err := ReceiptKeyIn(v, dir)
	if err != nil || !again.Equal(old) {
		t.Fatalf("the key read back from the vault: %v", err)
	}
}
