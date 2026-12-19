// Package vault stores API keys and other secrets locally, per user, encrypted.
//
// Secrets are kept in <kite dir>/secrets.enc, encrypted with AES-256-GCM.
// The 32-byte master key lives in <kite dir>/master.key with 0600 permissions.
// On Windows the master key is additionally protected with DPAPI, so it can only
// be decrypted by the same Windows user account. On macOS and Linux it can be
// kept under a key in the OS keychain (keychain.go). Secrets never leave the
// machine.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	keyFile     = "master.key"
	secretsFile = "secrets.enc"
)

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// Vault is an encrypted key-value store for secrets.
type Vault struct {
	dir    string
	mu     sync.Mutex
	opened []byte // master key of a passphrase-locked vault, once unlocked
	// A space is a second store under the same master key: root is the vault
	// it belongs to and space its name. Both are empty for the vault itself.
	root  *Vault
	space string
}

// Space returns a separate store that shares this vault's master key, and
// with it the passphrase lock, but none of its names: what is kept in a
// space cannot be reached by a secret's name.
func (v *Vault) Space(name string) *Vault {
	return &Vault{dir: v.dir, root: v, space: name}
}

func (v *Vault) dataFile() string {
	if v.space != "" {
		return filepath.Join(v.dir, v.space+".enc")
	}
	return filepath.Join(v.dir, secretsFile)
}

// aad binds a ciphertext to the store it was written for, so a file of one
// space cannot be passed off as another's.
func (v *Vault) aad() []byte {
	if v.space != "" {
		return []byte("kite-vault-v1:" + v.space)
	}
	return []byte("kite-vault-v1")
}

// Open returns the vault in dir.
func Open(dir string) *Vault { return &Vault{dir: dir} }

// DeriveKey is a key for one purpose, derived from the master key (made if
// there is none yet): Kite's own uses get a key that only the vault can give
// and that is not any secret's value. It fails while the vault is locked.
func (v *Vault) DeriveKey(purpose string) ([]byte, error) {
	if v.root != nil {
		return v.root.DeriveKey(purpose)
	}
	v.mu.Lock()
	master, err := v.masterKey(true)
	v.mu.Unlock()
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, master)
	m.Write([]byte("kite-derived-v1:" + purpose))
	return m.Sum(nil), nil
}

// Dir is the directory the vault lives in.
func (v *Vault) Dir() string { return v.dir }

// ValidName reports whether name can be used as a secret name.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Set stores a secret.
func (v *Vault) Set(name, value string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid secret name %q (letters, digits, _ . - only)", name)
	}
	if value == "" {
		return errors.New("empty secret value")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return err
	}
	m[name] = value
	return v.save(m)
}

// Get returns a secret and whether it exists.
func (v *Vault) Get(name string) (string, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return "", false, err
	}
	s, ok := m[name]
	return s, ok, nil
}

// Delete removes a secret.
func (v *Vault) Delete(name string) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return false, err
	}
	if _, ok := m[name]; !ok {
		return false, nil
	}
	delete(m, name)
	return true, v.save(m)
}

// Names lists stored secret names (never values).
func (v *Vault) Names() ([]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// All returns every secret by name. Callers must not log or persist the values.
func (v *Vault) All() (map[string]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.load()
}

// Add makes the redactor hide one more value, in its plain and encoded forms.
func (r *Redactor) Add(value string) {
	if r == nil || len(value) < 6 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range forms(value) {
		dup := false
		for _, v := range r.values {
			dup = dup || v == f
		}
		if !dup {
			r.values = append(r.values, f)
		}
	}
	// longest first so overlapping secrets are fully replaced
	sort.Slice(r.values, func(i, j int) bool { return len(r.values[i]) > len(r.values[j]) })
}

// Values returns all secret values, used to redact tool output.
func (v *Vault) Values() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(m))
	for _, s := range m {
		if len(s) >= 6 {
			out = append(out, s)
		}
	}
	return out
}

func (v *Vault) masterKey(create bool) ([]byte, error) {
	if v.root != nil {
		v.root.mu.Lock()
		defer v.root.mu.Unlock()
		return v.root.masterKey(create)
	}
	path := filepath.Join(v.dir, keyFile)
	data, err := os.ReadFile(path)
	if err == nil && bytes.HasPrefix(data, []byte(lockMagic)) {
		if v.opened != nil {
			return v.opened, nil
		}
		pass := os.Getenv("KITE_PASSPHRASE")
		if pass == "" {
			return nil, ErrLocked
		}
		wrapped, err := openWith(pass, lockMagic, data)
		if err != nil {
			return nil, err
		}
		key, err := unprotect(wrapped)
		if err != nil {
			return nil, err
		}
		v.opened = key
		return key, nil
	}
	if err == nil {
		key, err := unprotect(data)
		if err != nil {
			return nil, fmt.Errorf("unlock master key: %w", err)
		}
		if len(key) != 32 {
			return nil, errors.New("master key is corrupt")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) || !create {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	wrapped, err := protect(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(v.dir, 0o700); err != nil {
		return nil, err
	}
	if err := writeAtomic(path, wrapped); err != nil {
		return nil, err
	}
	return key, nil
}

func (v *Vault) load() (map[string]string, error) {
	m := map[string]string{}
	data, err := os.ReadFile(v.dataFile())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := v.masterKey(false)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(data) < gcm.NonceSize() {
		return nil, errors.New("secrets file is corrupt")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], v.aad())
	if err != nil {
		return nil, errors.New("cannot decrypt secrets (wrong master key or corrupt file)")
	}
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (v *Vault) save(m map[string]string) error {
	key, err := v.masterKey(true)
	if err != nil {
		return err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	out := gcm.Seal(nonce, nonce, plain, v.aad())
	return writeAtomic(v.dataFile(), out)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// Redactor replaces known secret values in text.
type Redactor struct {
	mu       sync.RWMutex
	values   []string
	pairs    []namedValue
	pairSeen map[string]bool
}

// NewRedactor builds a redactor from secret values (short values are ignored).
func NewRedactor(values ...string) *Redactor {
	r := &Redactor{}
	for _, v := range values {
		r.Add(v)
	}
	return r
}

// forms returns a value together with the encodings it commonly comes back
// in: inside JSON, in a URL, and base64.
func forms(v string) []string {
	out := []string{v}
	add := func(s string) {
		if s != v && len(s) >= 6 {
			out = append(out, s)
		}
	}
	if b, err := json.Marshal(v); err == nil {
		add(string(b[1 : len(b)-1]))
	}
	add(url.QueryEscape(v))
	add(url.PathEscape(v))
	add(percentAll(v))
	add(base64.StdEncoding.EncodeToString([]byte(v)))
	// inside a longer base64 text the value starts at any of three offsets;
	// the characters that only its own bytes decide are the same each time
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for k := 0; k < 3; k++ {
			if mid := base64Inner(enc, v, k); len(mid) >= 8 {
				out = append(out, mid)
			}
		}
	}
	add(hex.EncodeToString([]byte(v)))
	add(strings.ToUpper(hex.EncodeToString([]byte(v))))
	// Not handled: a value printed with something between its characters
	// (spaces, newlines, one character per line) or encoded twice.
	// A multi-line secret (a PEM key) often comes back a few lines at a
	// time, or re-wrapped. Each line long enough to be unique is hidden on
	// its own; the BEGIN/END markers are not secret.
	if strings.ContainsAny(v, "\r\n") {
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			line = strings.TrimSpace(line)
			if len(line) >= 16 && !strings.HasPrefix(line, "-----") {
				out = append(out, line)
			}
		}
	}
	return out
}

// base64Inner is the part of the base64 of v, placed k bytes into a longer
// text, that depends on the bytes of v alone: the characters before and
// after it mix in the bytes around v.
func base64Inner(enc *base64.Encoding, v string, k int) string {
	n := len(v)
	full := enc.EncodeToString(append(make([]byte, k), v...))
	start := (8*k + 5) / 6
	end := 8 * (k + n) / 6
	if end <= start || end > len(full) {
		return ""
	}
	return full[start:end]
}

// percentAll encodes every byte of v as %XX, as some clients do.
func percentAll(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		fmt.Fprintf(&b, "%%%02X", v[i])
	}
	return b.String()
}

// TrimPartial is for output that was cut before it could be redacted: head
// is what was kept before the cut, tail what was kept after it. A secret that
// straddled the cut is no longer whole, so Redact would miss it. TrimPartial
// removes from the end of head any text that starts a known secret, and from
// the start of tail any text that ends one.
func (r *Redactor) TrimPartial(head, tail string) (string, string) {
	if r == nil {
		return head, tail
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	const least = 4 // shorter overlaps are chance, and say nothing
	cutHead, cutTail := 0, 0
	for _, v := range r.values {
		for n := min(len(v)-1, len(head)); n >= least && n > cutHead; n-- {
			if strings.HasSuffix(head, v[:n]) {
				cutHead = n
				break
			}
		}
		for n := min(len(v)-1, len(tail)); n >= least && n > cutTail; n-- {
			if strings.HasPrefix(tail, v[len(v)-n:]) {
				cutTail = n
				break
			}
		}
	}
	return head[:len(head)-cutHead], tail[cutTail:]
}

// maxPairs bounds how many name/value pairs a redactor keeps.
const maxPairs = 4000

type namedValue struct {
	name, value string
	re          *regexp.Regexp
}

// AddPair hides value wherever it is shown as the value of name ("NAME=value",
// "name: value", "\"name\": \"value\""). It is for values too short or too
// ordinary to hide everywhere: on their own they stay readable. It reports
// false when the redactor holds as many pairs as it keeps.
func (r *Redactor) AddPair(name, value string) bool {
	if r == nil || name == "" || value == "" {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := name + "\x00" + value
	if r.pairSeen[key] {
		return true
	}
	if len(r.pairs) >= maxPairs {
		return false
	}
	if r.pairSeen == nil {
		r.pairSeen = map[string]bool{}
	}
	r.pairSeen[key] = true
	re := regexp.MustCompile(`(\b` + regexp.QuoteMeta(name) + `["']?\s*[=:]\s*["']?)` + regexp.QuoteMeta(value))
	r.pairs = append(r.pairs, namedValue{name: name, value: value, re: re})
	return true
}

// Redact hides secret values.
func (r *Redactor) Redact(s string) string {
	if r == nil {
		return s
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, v := range r.values {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, "[REDACTED]")
		}
	}
	for _, p := range r.pairs {
		if strings.Contains(s, p.name) && strings.Contains(s, p.value) {
			s = p.re.ReplaceAllString(s, "${1}[REDACTED]")
		}
	}
	return s
}
