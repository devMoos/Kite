package server

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// idempotencyTTL is how long a key is remembered. The record lives in memory:
// a restart forgets it, which is the same as the key having expired.
const idempotencyTTL = 24 * time.Hour

// idempotency remembers which session a POST /sessions with an
// Idempotency-Key header made, so a client that retries after a timeout gets
// the same session instead of a second run.
type idempotency struct {
	mu sync.Mutex
	m  map[string]*idemEntry
}

type idemEntry struct {
	done    chan struct{} // closed when the first request has its answer
	body    string        // hash of the first request's body
	sess    store.Session
	ok      bool
	expires time.Time
}

func bodyHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// begin returns the entry for a key and whether this caller is the first to
// use it. The first caller must call finish.
func (i *idempotency) begin(key string, body []byte) (e *idemEntry, first bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	now := time.Now()
	if i.m == nil {
		i.m = map[string]*idemEntry{}
	}
	for k, old := range i.m {
		if now.After(old.expires) {
			delete(i.m, k)
		}
	}
	if e, ok := i.m[key]; ok {
		return e, false
	}
	e = &idemEntry{done: make(chan struct{}), body: bodyHash(body), expires: now.Add(idempotencyTTL)}
	i.m[key] = e
	return e, true
}

// finish records the first request's result. A failed request is forgotten,
// so the client may try again with the same key.
func (i *idempotency) finish(key string, e *idemEntry, sess store.Session, ok bool) {
	i.mu.Lock()
	e.sess, e.ok = sess, ok
	if !ok {
		delete(i.m, key)
	}
	i.mu.Unlock()
	close(e.done)
}
