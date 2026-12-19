package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
	"github.com/devmoos/kite/internal/version"
)

// CheckSessionWith re-checks a stored run with extra invariants added: a
// what-if. Violations of the extra invariants are the actions that ran and
// that those guardrails would have blocked.
func CheckSessionWith(ctx context.Context, st *store.Store, sessionID string, extra []string) (TrajectoryReport, error) {
	t := NewTrajectory(extra)
	if err := replay(ctx, st, sessionID, func(e *store.Event, d map[string]any) { t.Observe(e.Type, d) }); err != nil {
		return TrajectoryReport{}, err
	}
	return t.Check(), nil
}

// A Receipt is a compact, checkable record of a run: a hash chain over every
// stored event plus the trajectory verdict. Anyone holding the receipt can
// later tell whether the log it was made from has been changed.
type Receipt struct {
	SessionID  string      `json:"session_id"`
	Title      string      `json:"title"`
	Workspace  string      `json:"workspace"`
	Status     string      `json:"status"`
	Events     int         `json:"events"`
	Head       string      `json:"head"` // sha256 chain over the events, hex
	OK         bool        `json:"invariants_hold"`
	Facts      int         `json:"facts"`
	Rules      int         `json:"rules"`
	Invariants []string    `json:"invariants"`
	Violations []Violation `json:"violations"`
	IssuedAt   time.Time   `json:"issued_at"`
	Kite       string      `json:"kite"`
	// Alg, PublicKey, KeyID and Signature make the receipt checkable by
	// anyone: an Ed25519 signature over every other field. The private key
	// never leaves the machine that issued the receipt; the public key
	// travels with it, and a reader who knows which key to expect pins it.
	Alg       string `json:"alg,omitempty"`
	PublicKey string `json:"public_key,omitempty"`
	KeyID     string `json:"key_id,omitempty"`
	Signature string `json:"signature,omitempty"`
}

// ReceiptAlg is the signature scheme of receipts.
const ReceiptAlg = "ed25519"

// ReceiptKey returns this installation's signing key, creating it on first
// use. The file holds the 32-byte seed in hex, beside the database, readable
// by the owner only.
func ReceiptKey(dir string) (ed25519.PrivateKey, error) {
	if dir == "" {
		return nil, errors.New("no Kite directory to keep the receipt key in")
	}
	path := filepath.Join(dir, "receipt.key")
	if b, err := os.ReadFile(path); err == nil {
		seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, fmt.Errorf("%s is not a receipt key", path)
		}
		return ed25519.NewKeyFromSeed(seed), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return ReceiptKey(dir) // another process made it first
	}
	if err != nil {
		return nil, err
	}
	_, werr := f.WriteString(hex.EncodeToString(seed) + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, werr
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ReceiptKeyIn is the signing key of receipts and audit exports, kept in
// the vault: a key in a file beside the database can be read by whoever can
// change the database, and then sign whatever they changed. A key still in
// receipt.key moves into the vault, and the file is removed. Without a vault,
// or while it is locked, the file is used as before.
func ReceiptKeyIn(v *vault.Vault, dir string) (ed25519.PrivateKey, error) {
	if v == nil {
		return ReceiptKey(dir)
	}
	sys := v.Space("system")
	if hexSeed, ok, err := sys.Get("receipt_key"); err == nil && ok {
		seed, err := hex.DecodeString(hexSeed)
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, errors.New("the receipt key in the vault is not valid")
		}
		return ed25519.NewKeyFromSeed(seed), nil
	} else if err != nil {
		return ReceiptKey(dir) // locked: the file, as before
	}
	var key ed25519.PrivateKey
	path := filepath.Join(dir, "receipt.key")
	_, statErr := os.Stat(path)
	if statErr == nil {
		k, err := ReceiptKey(dir) // the key receipts were signed with so far
		if err != nil {
			return nil, err
		}
		key = k
	} else {
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
		key = ed25519.NewKeyFromSeed(seed)
	}
	if err := sys.Set("receipt_key", hex.EncodeToString(key.Seed())); err != nil {
		return nil, err
	}
	if statErr == nil {
		_ = os.Remove(path)
	}
	return key, nil
}

// PublicKeyHex is the public half of a receipt key, as it appears in receipts.
func PublicKeyHex(key ed25519.PrivateKey) string {
	return hex.EncodeToString(key.Public().(ed25519.PublicKey))
}

func keyID(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:6])
}

// signedBytes is what the signature covers: the receipt without it.
func (r *Receipt) signedBytes() []byte {
	c := *r
	c.Signature = ""
	body, _ := json.Marshal(&c)
	return body
}

// Sign signs the receipt.
func (r *Receipt) Sign(key ed25519.PrivateKey) {
	pub := key.Public().(ed25519.PublicKey)
	r.Alg, r.PublicKey, r.KeyID = ReceiptAlg, hex.EncodeToString(pub), keyID(pub)
	r.Signature = hex.EncodeToString(ed25519.Sign(key, r.signedBytes()))
}

// ErrUnsigned is returned for a receipt that carries no signature.
var ErrUnsigned = errors.New("the receipt is not signed")

// CheckSignature reports whether the receipt is intact: signed by the key it
// names and not edited since. It needs nothing but the receipt, so it works
// on any machine. That alone does not say whose key it is; pass the public
// key you expect (hex) as trusted to pin it, or "" to skip that.
func (r *Receipt) CheckSignature(trusted string) error {
	switch {
	case r.Signature == "":
		return ErrUnsigned
	case r.Alg != ReceiptAlg:
		return fmt.Errorf("the receipt uses an older signature format (%q) that only the issuing machine could check; make a new receipt", r.Alg)
	}
	pub, err := hex.DecodeString(r.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("the receipt's public key is malformed")
	}
	sig, err := hex.DecodeString(r.Signature)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), r.signedBytes(), sig) {
		return errors.New("the signature does not match: the receipt was edited after it was issued")
	}
	if trusted = strings.ToLower(strings.TrimSpace(trusted)); trusted != "" && trusted != strings.ToLower(r.PublicKey) {
		return fmt.Errorf("the receipt is intact, but it was signed with another key (%s) than the one expected", r.KeyID)
	}
	return nil
}

func replay(ctx context.Context, st *store.Store, sessionID string, fn func(*store.Event, map[string]any)) error {
	var after int64
	for {
		evs, err := st.ListEvents(ctx, sessionID, after, 1000)
		if err != nil {
			return err
		}
		for _, e := range evs {
			fn(e, decodeData(e.Data))
			after = e.Seq
		}
		if len(evs) < 1000 {
			return nil
		}
	}
}

// MakeReceipt builds the receipt of a stored run.
func MakeReceipt(ctx context.Context, st *store.Store, sessionID string) (*Receipt, error) {
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	t := NewTrajectory(nil)
	head := make([]byte, sha256.Size)
	n := 0
	err = replay(ctx, st, sess.ID, func(e *store.Event, d map[string]any) {
		t.Observe(e.Type, d)
		h := sha256.New()
		h.Write(head)
		h.Write([]byte(strconv.FormatInt(e.Seq, 10)))
		h.Write([]byte{0})
		h.Write([]byte(e.Type))
		h.Write([]byte{0})
		h.Write(e.Data)
		head = h.Sum(nil)
		n++
	})
	if err != nil {
		return nil, err
	}
	rep := t.Check()
	r := &Receipt{SessionID: sess.ID, Title: sess.Title, Workspace: sess.Workspace, Status: sess.Status, Events: n, Head: hex.EncodeToString(head),
		OK: rep.OK, Facts: rep.Facts, Rules: rep.Rules, Invariants: rep.Invariants, Violations: rep.Violations, IssuedAt: time.Now().UTC(), Kite: version.Version}
	if r.Invariants == nil {
		r.Invariants = []string{}
	}
	if r.Violations == nil {
		r.Violations = []Violation{}
	}
	return r, nil
}

// VerifyReceipt compares a receipt with the log stored now. A run that
// continued after the receipt was issued has more events; that is reported
// separately from a log whose earlier events were changed.
func VerifyReceipt(ctx context.Context, st *store.Store, r *Receipt) error {
	now, err := MakeReceipt(ctx, st, r.SessionID)
	if err != nil {
		return err
	}
	switch {
	case now.Events < r.Events:
		return fmt.Errorf("the stored log has %d events, the receipt covers %d: events were removed", now.Events, r.Events)
	case now.Events > r.Events:
		return fmt.Errorf("the stored log has %d events, the receipt covers %d: the run continued after the receipt was issued, make a new one", now.Events, r.Events)
	case now.Head != r.Head:
		return errors.New("the stored log does not match the receipt: an event was changed")
	case now.OK != r.OK:
		return errors.New("the trajectory verdict differs from the receipt")
	}
	return nil
}

// UndoChanges restores the files this run changed and records it.
func (a *Agent) UndoChanges() (int, error) {
	n := len(a.env.Changes.Changes())
	if n == 0 {
		return 0, nil
	}
	if err := a.env.Changes.Undo(); err != nil {
		return 0, err
	}
	a.emit("reverted", map[string]any{"files": n})
	a.emit("changes", map[string]any{"files": []any{}})
	return n, nil
}

func decodeData(raw []byte) map[string]any {
	var d map[string]any
	_ = json.Unmarshal(raw, &d)
	return d
}
