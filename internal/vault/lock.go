package vault

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// A passphrase lock wraps the master key: the key file then holds the key
// encrypted under a key derived from the passphrase (PBKDF2-SHA256, 600 000
// rounds, AES-256-GCM). Without the passphrase the vault cannot be read, even
// by someone who copies the whole Kite directory. The passphrase is never
// stored; an unlocked key lives only in the memory of the running process.

const (
	lockMagic   = "KITEPW1\n"
	exportMagic = "KITEEXPORT1\n"
	kdfRounds   = 600_000
)

// ErrLocked is returned when the vault needs a passphrase that was not given.
var ErrLocked = errors.New("the vault is locked: start kite in a terminal to enter the passphrase, or set KITE_PASSPHRASE")

// ErrPassphrase is returned for a wrong passphrase.
var ErrPassphrase = errors.New("wrong passphrase")

func derive(pass string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, pass, salt, kdfRounds, 32)
}

func sealWith(pass string, magic string, plain []byte) ([]byte, error) {
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	k, err := derive(pass, salt)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(k)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	out := append([]byte(magic), salt...)
	out = append(out, nonce...)
	return gcm.Seal(out, nonce, plain, []byte(magic)), nil
}

func openWith(pass string, magic string, data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(magic)) {
		return nil, errors.New("not a Kite " + magic[:len(magic)-1] + " file")
	}
	body := data[len(magic):]
	if len(body) < 16+12 {
		return nil, errors.New("file is corrupt")
	}
	k, err := derive(pass, body[:16])
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(k)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	plain, err := gcm.Open(nil, body[16:16+ns], body[16+ns:], []byte(magic))
	if err != nil {
		return nil, ErrPassphrase
	}
	return plain, nil
}

// Locked reports whether the vault is protected by a passphrase.
func (v *Vault) Locked() bool {
	data, err := os.ReadFile(filepath.Join(v.dir, keyFile))
	return err == nil && bytes.HasPrefix(data, []byte(lockMagic))
}

// Unlocked reports whether the vault can be read right now.
func (v *Vault) Unlocked() bool {
	if !v.Locked() {
		return true
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := v.masterKey(false)
	return err == nil
}

// Unlock checks the passphrase and keeps the opened key in memory for this process.
func (v *Vault) Unlock(pass string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(v.dir, keyFile))
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(data, []byte(lockMagic)) {
		return nil
	}
	wrapped, err := openWith(pass, lockMagic, data)
	if err != nil {
		return err
	}
	key, err := unprotect(wrapped)
	if err != nil {
		return err
	}
	v.opened = key
	return nil
}

// Forget drops the opened key from memory.
func (v *Vault) Forget() {
	v.mu.Lock()
	v.opened = nil
	v.mu.Unlock()
}

// SetPassphrase adds, changes or (with an empty next) removes the passphrase.
// old must be the current passphrase when the vault is already locked.
func (v *Vault) SetPassphrase(old, next string) error {
	if v.Locked() {
		if err := v.Unlock(old); err != nil {
			return err
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := v.masterKey(true)
	if err != nil {
		return err
	}
	wrapped, err := protect(key)
	if err != nil {
		return err
	}
	out := wrapped
	if next != "" {
		if len(next) < 8 {
			return errors.New("the passphrase must be at least 8 characters")
		}
		if out, err = sealWith(next, lockMagic, wrapped); err != nil {
			return err
		}
	}
	if err := writeAtomic(filepath.Join(v.dir, keyFile), out); err != nil {
		return err
	}
	v.opened = key
	return nil
}

// Export returns every secret encrypted under pass, for a backup or a move to
// another machine of yours.
func (v *Vault) Export(pass string) ([]byte, error) {
	if len(pass) < 8 {
		return nil, errors.New("the export passphrase must be at least 8 characters")
	}
	v.mu.Lock()
	m, err := v.load()
	v.mu.Unlock()
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return sealWith(pass, exportMagic, plain)
}

// Import adds the secrets of an export. Existing names are kept unless
// overwrite is set. It returns how many were written.
func (v *Vault) Import(data []byte, pass string, overwrite bool) (int, error) {
	plain, err := openWith(pass, exportMagic, data)
	if err != nil {
		return 0, err
	}
	var in map[string]string
	if err := json.Unmarshal(plain, &in); err != nil {
		return 0, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return 0, err
	}
	n := 0
	for k, val := range in {
		if !ValidName(k) || val == "" {
			continue
		}
		if _, exists := m[k]; exists && !overwrite {
			continue
		}
		m[k] = val
		n++
	}
	if n == 0 {
		return 0, nil
	}
	return n, v.save(m)
}
