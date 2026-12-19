package server

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func TestHSTSBehindATrustedProxyThatEndsTLS(t *testing.T) {
	cfg := config.Default()
	cfg.Server.TrustedProxies = []string{"10.0.0.5"}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	hsts := func(peer, proto string) string {
		req := httptest.NewRequest("GET", "/health", nil)
		req.RemoteAddr = peer + ":4000"
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Header().Get("Strict-Transport-Security")
	}
	if hsts("10.0.0.5", "https") == "" {
		t.Fatal("no HSTS from behind the trusted proxy")
	}
	if got := hsts("10.0.0.5", "http"); got != "" {
		t.Fatalf("HSTS over plain http: %q", got)
	}
	if got := hsts("203.0.113.9", "https"); got != "" {
		t.Fatalf("HSTS because a stranger said https: %q", got)
	}
}
