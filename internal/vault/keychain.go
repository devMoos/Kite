package vault

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// With the OS keychain on, master.key no longer holds the master key itself:
// it holds the key encrypted under a second key that lives in the keychain
// (macOS Keychain, or the Secret Service on Linux). A copy of the Kite
// directory is then of no use without the user's keychain.
//
//	KITEKC1\n<item id>\n<nonce><AES-256-GCM of the master key>
const keychainMagic = "KITEKC1\n"

// keychainBackend is where the second key is kept.
type keychainBackend interface {
	Name() string
	Store(id string, secret []byte) error
	Load(id string) ([]byte, error)
	Delete(id string) error
}

var (
	kcMu      sync.Mutex
	kcBackend keychainBackend // nil: this system has none Kite can use
	kcID      string          // the item the current master.key is wrapped under
)

// KeychainName names the OS keychain Kite can use here, or "" when there is
// none (on Windows the master key is already bound to the account by DPAPI).
func KeychainName() string {
	kcMu.Lock()
	defer kcMu.Unlock()
	if kcBackend == nil {
		return ""
	}
	return kcBackend.Name()
}

// kcWrap encrypts the master key under the keychain item id.
func kcWrap(key []byte, id string) ([]byte, error) {
	if kcBackend == nil {
		return nil, errors.New("no OS keychain is available here")
	}
	kek, err := kcBackend.Load(id)
	if err != nil {
		return nil, fmt.Errorf("read the key from the %s: %w", kcBackend.Name(), err)
	}
	if len(kek) != 32 {
		return nil, fmt.Errorf("the key in the %s is not one of Kite's", kcBackend.Name())
	}
	gcm, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	out := append([]byte(keychainMagic+id+"\n"), nonce...)
	return gcm.Seal(out, nonce, key, []byte(keychainMagic+id)), nil
}

// kcUnwrap opens what kcWrap wrote and remembers the item, so that a later
// write of master.key (a new passphrase, a rotation) stays under it.
func kcUnwrap(data []byte) ([]byte, error) {
	rest := data[len(keychainMagic):]
	i := bytes.IndexByte(rest, '\n')
	if i <= 0 {
		return nil, errors.New("master key is corrupt")
	}
	id, sealed := string(rest[:i]), rest[i+1:]
	if kcBackend == nil {
		return nil, errors.New("the master key is kept in an OS keychain that is not available here")
	}
	kek, err := kcBackend.Load(id)
	if err != nil {
		return nil, fmt.Errorf("the master key is kept in the %s and could not be read from it: %w", kcBackend.Name(), err)
	}
	gcm, err := newGCM(kek)
	if err != nil || len(sealed) < gcm.NonceSize() {
		return nil, errors.New("master key is corrupt")
	}
	key, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], []byte(keychainMagic+id))
	if err != nil {
		return nil, fmt.Errorf("the key in the %s does not open the master key", kcBackend.Name())
	}
	kcID = id
	return key, nil
}

// wrapForDisk is what protect does on systems with a keychain: under the
// keychain item when one is in use, as it is otherwise.
func wrapForDisk(key []byte) ([]byte, error) {
	kcMu.Lock()
	defer kcMu.Unlock()
	if kcID == "" {
		return append([]byte(nil), key...), nil
	}
	return kcWrap(key, kcID)
}

// unwrapFromDisk is the other direction.
func unwrapFromDisk(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(keychainMagic)) {
		return data, nil
	}
	kcMu.Lock()
	defer kcMu.Unlock()
	return kcUnwrap(data)
}

// InKeychain reports whether this vault's master key is kept under the OS
// keychain. A vault locked with a passphrase answers false until unlocked:
// the passphrase layer is outside.
func (v *Vault) InKeychain() bool {
	data, err := os.ReadFile(filepath.Join(v.dir, keyFile))
	return err == nil && bytes.HasPrefix(data, []byte(keychainMagic))
}

// UseKeychain moves the master key under the OS keychain (on) or back into
// master.key alone (off). The secrets themselves are not touched.
func (v *Vault) UseKeychain(on bool) error {
	if v.root != nil {
		return v.root.UseKeychain(on)
	}
	if v.Locked() {
		return errors.New("the vault has a passphrase: remove it first (kite secrets passwd), then set it again afterwards")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := v.masterKey(true)
	if err != nil {
		return err
	}
	kcMu.Lock()
	defer kcMu.Unlock()
	path := filepath.Join(v.dir, keyFile)
	if !on {
		old := kcID
		if old == "" {
			return nil
		}
		if err := writeAtomic(path, key); err != nil {
			return err
		}
		kcID = ""
		if kcBackend != nil {
			_ = kcBackend.Delete(old) // the file no longer needs it
		}
		return nil
	}
	if kcBackend == nil {
		return errors.New("no OS keychain is available here")
	}
	if kcID != "" {
		return nil
	}
	raw := make([]byte, 8)
	kek := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return err
	}
	if _, err := io.ReadFull(rand.Reader, kek); err != nil {
		return err
	}
	id := "kite-" + hex.EncodeToString(raw)
	if err := kcBackend.Store(id, kek); err != nil {
		return fmt.Errorf("store a key in the %s: %w", kcBackend.Name(), err)
	}
	// read it back before the file depends on it
	if back, err := kcBackend.Load(id); err != nil || !bytes.Equal(back, kek) {
		_ = kcBackend.Delete(id)
		return fmt.Errorf("the %s did not give back the key that was stored in it", kcBackend.Name())
	}
	wrapped, err := kcWrap(key, id)
	if err != nil {
		_ = kcBackend.Delete(id)
		return err
	}
	if err := writeAtomic(path, wrapped); err != nil {
		_ = kcBackend.Delete(id)
		return err
	}
	kcID = id
	return nil
}

// hexSecret and fromHexSecret carry the key through tools that take text.
func hexSecret(b []byte) string { return hex.EncodeToString(b) }

func fromHexSecret(s string) ([]byte, error) {
	return hex.DecodeString(strings.TrimSpace(s))
}
