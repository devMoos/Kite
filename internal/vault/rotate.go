package vault

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Rotate replaces the master key: every store of the vault (the secrets and
// each space) is decrypted with the old key and written again under a new
// one. pass is the vault's passphrase when it has one; the new key is locked
// with the same passphrase.
//
// The old key file and the old stores are kept beside the new ones with the
// ending ".old" until everything is in place, and removed after. If the
// machine stops in between, the ".old" files are a complete vault: Rotate
// refuses to run again while they exist and says how to put them back.
//
// It returns how many stores were written again.
func (v *Vault) Rotate(pass string) (int, error) {
	if v.root != nil {
		return 0, errors.New("rotate the vault itself, not one of its spaces")
	}
	if left, _ := filepath.Glob(filepath.Join(v.dir, "*.old")); len(left) > 0 {
		return 0, fmt.Errorf("an earlier rotation did not finish: %s still exists. To go back to the old key, rename every *.old file in %s to its name without .old; then run this again", filepath.Base(left[0]), v.dir)
	}
	locked := v.Locked()
	if locked {
		if err := v.Unlock(pass); err != nil {
			return 0, err
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	oldKey, err := v.masterKey(false)
	if errors.Is(err, os.ErrNotExist) {
		return 0, errors.New("the vault has no key yet: there is nothing to rotate")
	}
	if err != nil {
		return 0, err
	}
	oldGCM, err := newGCM(oldKey)
	if err != nil {
		return 0, err
	}
	newKey := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, newKey); err != nil {
		return 0, err
	}
	fresh, err := newGCM(newKey)
	if err != nil {
		return 0, err
	}

	// decrypt every store first: nothing is written unless all of them open
	files, err := filepath.Glob(filepath.Join(v.dir, "*.enc"))
	if err != nil {
		return 0, err
	}
	type store struct {
		path string
		out  []byte
	}
	var stores []store
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".enc")
		aad := []byte("kite-vault-v1:" + name)
		if filepath.Base(path) == secretsFile {
			aad = []byte("kite-vault-v1")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return 0, err
		}
		if len(data) < oldGCM.NonceSize() {
			return 0, fmt.Errorf("%s is corrupt; nothing was changed", filepath.Base(path))
		}
		plain, err := oldGCM.Open(nil, data[:oldGCM.NonceSize()], data[oldGCM.NonceSize():], aad)
		if err != nil {
			return 0, fmt.Errorf("%s cannot be decrypted with the current key; nothing was changed", filepath.Base(path))
		}
		nonce := make([]byte, fresh.NonceSize())
		if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
			return 0, err
		}
		stores = append(stores, store{path, fresh.Seal(nonce, nonce, plain, aad)})
	}
	wrapped, err := protect(newKey)
	if err != nil {
		return 0, err
	}
	keyOut := wrapped
	if locked {
		if keyOut, err = sealWith(pass, lockMagic, wrapped); err != nil {
			return 0, err
		}
	}

	// keep the old files, then put the new ones in place: key first
	keyPath := filepath.Join(v.dir, keyFile)
	all := append([]string{keyPath}, files...)
	for _, p := range all {
		data, err := os.ReadFile(p)
		if err != nil {
			return 0, err
		}
		if err := writeAtomic(p+".old", data); err != nil {
			return 0, err
		}
	}
	if err := writeAtomic(keyPath, keyOut); err != nil {
		return 0, err
	}
	for _, s := range stores {
		if err := writeAtomic(s.path, s.out); err != nil {
			return 0, fmt.Errorf("%w (the old vault is in the *.old files in %s)", err, v.dir)
		}
	}
	// check the result before the old files go
	if data, err := os.ReadFile(keyPath); err != nil || len(data) == 0 {
		return 0, errors.New("the new key file could not be read back; the old vault is in the *.old files")
	}
	v.opened = nil
	if locked {
		v.opened = newKey
	}
	for _, p := range all {
		_ = os.Remove(p + ".old")
	}
	return len(stores), nil
}
