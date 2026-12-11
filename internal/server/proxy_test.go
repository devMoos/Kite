package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// Behind a trusted proxy, failed sign-ins are counted for the client the
// proxy names, so one bad client does not lock the others out. From any
// other peer the forwarding header is ignored, and "this machine only"
// never follows it.
func TestTrustedProxyCountsTheRealClient(t *testing.T) {
	newServer := func(proxies ...string) *Server {
		cfg := config.Default()
		cfg.Server.TrustedProxies = proxies
		st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		if _, _, err := st.CreateAPIKey(context.Background(), "k"); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		return New(agent.Deps{Config: cfg, Store: st, KiteDir: dir, Vault: vault.Open(dir)})
	}
	get := func(s *Server, peer, xff string) int {
		req := httptest.NewRequest("GET", "/sessions", nil)
		req.RemoteAddr = peer
		req.Header.Set("Authorization", "Bearer wrong")
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	const proxy = "10.0.0.5:4000"

	s := newServer("10.0.0.0/8")
	// one client behind the proxy guesses until it is locked out
	locked := false
	for i := 0; i < 40 && !locked; i++ {
		locked = get(s, proxy, "203.0.113.7") == http.StatusTooManyRequests
	}
	if !locked {
		t.Fatal("a client behind the proxy was never limited")
	}
	// another client behind the same proxy is not affected
	if got := get(s, proxy, "203.0.113.8"); got != http.StatusUnauthorized {
		t.Fatalf("a second client shares the first one's limit: %d", got)
	}
	// what a client wrote in front of the proxy's own entry does not count
	if got := get(s, proxy, "198.51.100.1, 203.0.113.7"); got != http.StatusTooManyRequests {
		t.Fatalf("a forged first hop moved the client out of its limit: %d", got)
	}
	// a chain of trusted proxies is skipped back to the client
	if got := get(s, proxy, "203.0.113.7, 10.0.0.9"); got != http.StatusTooManyRequests {
		t.Fatalf("the client behind two proxies was not recognised: %d", got)
	}

	// an untrusted peer cannot pick its own address
	u := newServer("10.0.0.0/8")
	locked = false
	for i := 0; i < 40 && !locked; i++ {
		locked = get(u, "198.51.100.20:999", "203.0.113."+string(rune('0'+i%10))) == http.StatusTooManyRequests
	}
	if !locked {
		t.Fatal("an untrusted peer escaped the limit by changing X-Forwarded-For")
	}

	// no proxies configured: the header is ignored as before
	n := newServer()
	for _, tc := range []struct{ peer, xff, want string }{
		{"198.51.100.20:1", "203.0.113.7", "198.51.100.20"},
		{"10.0.0.5:1", "203.0.113.7", "10.0.0.5"},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-Forwarded-For", tc.xff)
		if got := n.clientIP(req); got != tc.want {
			t.Errorf("clientIP(%s, %s) = %s, want %s", tc.peer, tc.xff, got, tc.want)
		}
	}

	// "this machine only" looks at the peer: a trusted proxy on loopback
	// that forwards a request does not make it local
	l := newServer("127.0.0.1")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	if l.localRequest(req) {
		t.Fatal("a forwarded request counted as local")
	}
	// nor does one the proxy sent without the header: a trusted proxy is
	// never this machine
	bare := httptest.NewRequest("PUT", "/secrets/x", strings.NewReader(`{"value":"v"}`))
	bare.RemoteAddr = "127.0.0.1:5000"
	if l.localRequest(bare) {
		t.Fatal("a request from a trusted proxy on loopback counted as local")
	}
	_, token, _ := l.deps.Store.CreateAPIKey(context.Background(), "p")
	bare.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	l.Handler().ServeHTTP(rec, bare)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("PUT /secrets/x through a trusted proxy on loopback: %d %s", rec.Code, rec.Body)
	}
	// without trusted proxies a bare loopback request is still local
	plain := httptest.NewRequest("GET", "/", nil)
	plain.RemoteAddr = "127.0.0.1:5000"
	if !n.localRequest(plain) {
		t.Fatal("a loopback request stopped being local")
	}
	if got := l.clientIP(req); got != "127.0.0.1" {
		t.Fatalf("clientIP = %s", got)
	}

	// a bad entry is a configuration error
	bad := config.Default()
	bad.Server.TrustedProxies = []string{"not-an-address"}
	if err := bad.Validate(); err == nil {
		t.Fatal("a bad trusted_proxies entry passed validation")
	}
	bad = config.Default()
	bad.Server.TLSCert = "cert.pem"
	if err := bad.Validate(); err == nil {
		t.Fatal("tls_cert without tls_key passed validation")
	}
}
