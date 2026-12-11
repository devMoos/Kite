package vault

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// memKeychain stands in for the OS keychain.
type memKeychain struct {
	items map[string][]byte
	down  bool
}

func (m *memKeychain) Name() string { return "test keychain" }
func (m *memKeychain) Store(id string, s []byte) error {
	if m.down {
		return errors.New("locked")
	}
	m.items[id] = append([]byte(nil), s...)
	return nil
}
func (m *memKeychain) Load(id string) ([]byte, error) {
	if s, ok := m.items[id]; ok && !m.down {
		return s, nil
	}
	return nil, errors.New("no such item")
}
func (m *memKeychain) Delete(id string) error { delete(m.items, id); return nil }

func withKeychain(t *testing.T) *memKeychain {
	t.Helper()
	m := &memKeychain{items: map[string][]byte{}}
	kcMu.Lock()
	oldBackend, oldID := kcBackend, kcID
	kcBackend, kcID = m, ""
	kcMu.Unlock()
	t.Cleanup(func() {
		kcMu.Lock()
		kcBackend, kcID = oldBackend, oldID
		kcMu.Unlock()
	})
	return m
}

// The wrapping itself, on every system: what is written holds neither key,
// opens only with the keychain item, and says so when the item is gone.
func TestKeychainWrap(t *testing.T) {
	m := withKeychain(t)
	kek := bytes.Repeat([]byte{7}, 32)
	_ = m.Store("kite-abc", kek)
	key := bytes.Repeat([]byte{9}, 32)
	kcMu.Lock()
	wrapped, err := kcWrap(key, "kite-abc")
	kcMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wrapped, key) || bytes.Contains(wrapped, kek) || !bytes.HasPrefix(wrapped, []byte(keychainMagic)) {
		t.Fatal("the wrapped form shows a key, or is not marked")
	}
	got, err := unwrapFromDisk(wrapped)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("unwrap: %v", err)
	}
	if plain, err := unwrapFromDisk(key); err != nil || !bytes.Equal(plain, key) {
		t.Fatal("a key that is not wrapped must pass through")
	}
	// moved to another item name: refused (the name is authenticated)
	_ = m.Store("kite-other", kek)
	moved := bytes.Replace(wrapped, []byte("kite-abc"), []byte("kite-other"), 1)
	if _, err := unwrapFromDisk(moved); err == nil {
		t.Error("a file pointed at another keychain item was opened")
	}
	m.down = true
	if _, err := unwrapFromDisk(wrapped); err == nil || !strings.Contains(err.Error(), "test keychain") {
		t.Errorf("with the keychain gone: %v", err)
	}
}
