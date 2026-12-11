package server

import (
	"bytes"
	"net/http"
	"strings"
	"sync"
	"time"
)

// idempotencyTTL is how long a key is remembered. The record lives in memory:
// a restart forgets it, which is the same as the key having expired.
const idempotencyTTL = 24 * time.Hour

// idempotency remembers the answer to a request that carried an
// Idempotency-Key header, so a client that retries after a timeout gets the
// first answer again instead of a second run.
type idempotency struct {
	mu sync.Mutex
	m  map[string]*idemEntry
}

type idemEntry struct {
	done    chan struct{} // closed when the first request has its answer
	status  int
	ctype   string
	body    []byte
	ok      bool
	expires time.Time
}

// begin returns the entry for a key and whether this caller is the first to
// use it. The first caller must call finish.
func (i *idempotency) begin(key string) (e *idemEntry, first bool) {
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
	e = &idemEntry{done: make(chan struct{}), expires: now.Add(idempotencyTTL)}
	i.m[key] = e
	return e, true
}

// finish records the first request's answer. An answer that is not a success
// is forgotten, so the client may try again with the same key.
func (i *idempotency) finish(key string, e *idemEntry, rec *answerRecorder) {
	i.mu.Lock()
	e.status, e.ctype, e.body = rec.status, rec.Header().Get("Content-Type"), rec.buf.Bytes()
	e.ok = rec.status >= 200 && rec.status < 300
	if !e.ok {
		delete(i.m, key)
	}
	i.mu.Unlock()
	close(e.done)
}

// answerRecorder passes an answer through and keeps a copy of it.
type answerRecorder struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (a *answerRecorder) WriteHeader(code int) {
	a.status = code
	a.ResponseWriter.WriteHeader(code)
}

func (a *answerRecorder) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	a.buf.Write(p)
	return a.ResponseWriter.Write(p)
}

// idempotent makes a handler honour the Idempotency-Key header: per API key,
// the first request with a key runs, and a later one with the same key gets
// the stored answer with "Idempotent-Replay: true". Requests without the
// header pass straight through. The key alone identifies the request: the
// client must not reuse one for something else.
func (s *Server) idempotent(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idem := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idem == "" {
			next(w, r)
			return
		}
		if len(idem) > 200 {
			writeErr(w, 400, "Idempotency-Key is longer than 200 characters")
			return
		}
		key := r.Method + " " + r.URL.Path + "\x00" + apiKey(r).ID + "\x00" + idem
		for {
			e, first := s.idem.begin(key)
			if first {
				rec := &answerRecorder{ResponseWriter: w}
				func() {
					defer func() {
						if rec.status == 0 {
							rec.status = http.StatusInternalServerError // the handler wrote nothing: do not keep it
						}
						s.idem.finish(key, e, rec)
					}()
					next(rec, r)
				}()
				return
			}
			select {
			case <-e.done:
			case <-r.Context().Done():
				return
			}
			if !e.ok {
				continue // the first request failed and was forgotten: this one is the first now
			}
			if e.ctype != "" {
				w.Header().Set("Content-Type", e.ctype)
			}
			w.Header().Set("Idempotent-Replay", "true")
			w.WriteHeader(e.status)
			_, _ = w.Write(e.body)
			return
		}
	}
}
