package agent

import (
	"context"
	"crypto/hmac"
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
	// KeyID and Signature bind the receipt to the installation that issued
	// it: an HMAC-SHA256 over every other field, made with a key that never
	// leaves that machine. Without them a receipt only proves that the log
	// matches it, not who wrote it or that its fields were left alone.
	KeyID     string `json:"key_id,omitempty"`
	Signature string `json:"signature,omitempty"`
}

// ReceiptKey returns this installation's signing key, creating it on first
// use. It lives beside the database, readable by the owner only.
func ReceiptKey(dir string) ([]byte, error) {
	if dir == "" {
		return nil, errors.New("no Kite directory to keep the receipt key in")
	}
	path := filepath.Join(dir, "receipt.key")
	if b, err := os.ReadFile(path); err == nil {
		key, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(key) < 32 {
			return nil, fmt.Errorf("%s is not a receipt key", path)
		}
		return key, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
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
	_, werr := f.WriteString(hex.EncodeToString(key) + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, werr
	}
	return key, nil
}

func keyID(key []byte) string {
	sum := sha256.Sum256(append([]byte("kite receipt key\x00"), key...))
	return hex.EncodeToString(sum[:6])
}

func (r *Receipt) mac(key []byte) string {
	c := *r
	c.Signature = ""
	body, _ := json.Marshal(&c)
	m := hmac.New(sha256.New, key)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// Sign binds the receipt to the key.
func (r *Receipt) Sign(key []byte) {
	r.KeyID = keyID(key)
	r.Signature = r.mac(key)
}

// ErrUnsigned is returned for a receipt that carries no signature.
var ErrUnsigned = errors.New("the receipt is not signed")

// CheckSignature reports whether the receipt was issued with this key and
// has not been edited since.
func (r *Receipt) CheckSignature(key []byte) error {
	switch {
	case r.Signature == "":
		return ErrUnsigned
	case r.KeyID != keyID(key):
		return fmt.Errorf("the receipt was signed with another key (%s), not this installation's (%s)", r.KeyID, keyID(key))
	}
	got, err := hex.DecodeString(r.Signature)
	want, _ := hex.DecodeString(r.mac(key))
	if err != nil || !hmac.Equal(got, want) {
		return errors.New("the signature does not match: the receipt was edited after it was issued")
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
