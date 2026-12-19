package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// ---------- who may see a session ----------

// sessionVisible reports whether the API key may see the session: its own
// sessions, and sessions nobody owns (started from the CLI on this machine).
// A session of another key is answered exactly like one that does not exist.
func (s *Server) sessionVisible(ctx context.Context, k *store.APIKey, sess *store.Session) bool {
	if k == nil {
		return sess.APIKeyID == ""
	}
	// the rule lives in the database (key_scope), where the list queries use it too
	return s.deps.Store.KeyMaySee(ctx, k.ID, sess.APIKeyID)
}

// tenantRefuses reports whether a route is closed to the key of a tenant. A
// tenant works with its own sessions and reads its own audit, cost and
// notices. Everything that belongs to the installation as a whole (keys,
// secrets, apps, connections, webhooks, schedules, settings, files and
// folders of the server machine) is not there for it: the answer is 404, as
// for something that does not exist. Like the role check, this is one rule on
// the path, so a new route is closed to tenants unless it is opened here.
func tenantRefuses(tenant, method, path string) bool {
	if tenant == "" {
		return false
	}
	if path == "/sessions" || strings.HasPrefix(path, "/sessions/") || path == "/auth/stream-token" {
		return false
	}
	if method == http.MethodGet {
		switch path {
		case "/audit", "/cost", "/stats", "/notifications", "/models", "/agents":
			return false
		}
	}
	return true
}

// tenantRoots are the directories a tenant's sessions may work in.
func (s *Server) tenantRoots(tenant string) []string {
	var out []string
	for _, r := range s.deps.Config.Tenants[tenant].WorkspaceRoots {
		if abs, err := filepath.Abs(r); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				abs = real
			}
			out = append(out, abs)
		}
	}
	return out
}

// ownsSession loads the session named in a /sessions/{id}/… route and checks
// that the caller may see it. It writes the 404 itself.
func (s *Server) ownsSession(w http.ResponseWriter, r *http.Request, k *store.APIKey) bool {
	id := r.PathValue("id")
	if id == "" || !strings.HasPrefix(r.URL.Path, "/sessions/") {
		return true
	}
	sess, err := s.deps.Store.GetSession(r.Context(), id)
	// a subagent's session belongs to whoever owns its parent
	if err == nil && sess.APIKeyID == "" && sess.ParentID != "" {
		if parent, perr := s.deps.Store.GetSession(r.Context(), sess.ParentID); perr == nil {
			sess = parent
		}
	}
	if err != nil || !s.sessionVisible(r.Context(), k, sess) {
		writeErr(w, 404, "session not found")
		return false
	}
	return true
}

// ---------- where a workspace may be ----------

// workspaceRoots are the directories API clients may use as, or inside of, a
// workspace: server.workspace_roots, or the user's home directory when that
// is not set.
func (s *Server) workspaceRoots() []string {
	roots := s.deps.Config.Server.WorkspaceRoots
	if len(roots) == 0 {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			roots = []string{home}
		}
	}
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if abs, err := filepath.Abs(r); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				abs = real
			}
			out = append(out, abs)
		}
	}
	return out
}

// checkWorkspace refuses a workspace path an API client must not reach: one
// that is not absolute, or lies outside every allowed root. Links are
// resolved first, so a link inside a root that points elsewhere is judged by
// where it points.
func (s *Server) checkWorkspace(ws string) error { return s.checkWorkspaceIn(s.workspaceRoots(), ws) }

// checkWorkspaceIn is checkWorkspace against a given set of roots.
func (s *Server) checkWorkspaceIn(roots []string, ws string) error {
	if ws == "" || !filepath.IsAbs(ws) {
		return errors.New("workspace must be an absolute path")
	}
	real := filepath.Clean(ws)
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	for _, root := range roots {
		if rel, err := filepath.Rel(root, real); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return nil
		}
	}
	return fmt.Errorf("workspace is outside the directories this server may use (%s); add its parent to server.workspace_roots in config.yaml", strings.Join(roots, ", "))
}

// ---------- failed sign-ins ----------

// peerIP is the address the connection came from.
func peerIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// overHTTPS says whether the browser reached the server over HTTPS: by its
// own TLS, or through a trusted proxy that ended TLS and says so. Behind
// such a proxy r.TLS is always nil, and HSTS would otherwise never be sent.
func (s *Server) overHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return s.trustedProxy(peerIP(r)) && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (s *Server) trustedProxy(addr string) bool {
	ip := net.ParseIP(addr)
	if ip == nil {
		return false
	}
	for _, n := range s.proxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP is the address limits are counted for. It is the peer of the
// connection, unless that peer is one of server.trusted_proxies: then it is
// the last address in X-Forwarded-For that is not itself a trusted proxy.
// From any other peer the header is ignored: anyone can write it.
//
// Checks for "this machine only" never use this: they look at the peer.
func (s *Server) clientIP(r *http.Request) string {
	peer := peerIP(r)
	if !s.trustedProxy(peer) {
		return peer
	}
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if net.ParseIP(hop) == nil {
			break // not an address: trust nothing to its left either
		}
		if !s.trustedProxy(hop) {
			return hop
		}
	}
	return peer
}

// ---------- stream tokens ----------

// A stream token lets a client that cannot set headers (EventSource) open an
// event stream without putting its API key in a URL. It is random, bound to
// the key that asked for it, short-lived and good for streams only.
const streamTokenTTL = 2 * time.Minute

type streamTokens struct {
	mu sync.Mutex
	m  map[string]streamToken
}

type streamToken struct {
	key     *store.APIKey
	expires time.Time
}

func (t *streamTokens) issue(k *store.APIKey) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := "kst_" + hex.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]streamToken{}
	}
	now := time.Now()
	for k, v := range t.m {
		if now.After(v.expires) {
			delete(t.m, k)
		}
	}
	t.m[tok] = streamToken{key: k, expires: now.Add(streamTokenTTL)}
	return tok, nil
}

func (t *streamTokens) key(tok string) *store.APIKey {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[tok]
	if !ok || time.Now().After(v.expires) {
		delete(t.m, tok)
		return nil
	}
	return v.key
}

func (s *Server) streamToken(w http.ResponseWriter, r *http.Request) {
	tok, err := s.streams.issue(apiKey(r))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"stream_token": tok, "expires_in": int(streamTokenTTL.Seconds())})
}
