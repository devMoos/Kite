package server

import (
	"encoding/json"
	"path/filepath"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// exchangeCode trades a sign-in code for its token, as the page does.
func exchangeCode(t *testing.T, h http.Handler, code string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/auth/oidc/exchange", strings.NewReader(`{"code":"`+code+`"}`)))
	var out struct {
		Token string `json:"token"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || !strings.HasPrefix(out.Token, "kses_") {
		t.Fatalf("exchange: %d %s", rec.Code, rec.Body)
	}
	return out.Token
}

// The callback's address carries a code, not the token. The code is good
// once and for a minute.
func TestSignInCodeIsGoodOnceForAMinute(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	s.oidc.codes = map[string]oidcCode{
		"kcode_fresh": {token: "kses_1", expires: time.Now().Add(oidcCodeLife)},
		"kcode_stale": {token: "kses_2", expires: time.Now().Add(-time.Second)},
	}
	trade := func(code string) int {
		rec := httptest.NewRecorder()
		s.oidcTrade(rec, httptest.NewRequest("POST", "/auth/oidc/exchange", strings.NewReader(`{"code":"`+code+`"}`)))
		return rec.Code
	}
	if code := trade("kcode_fresh"); code != 200 {
		t.Fatalf("a fresh code: %d", code)
	}
	if code := trade("kcode_fresh"); code != 400 {
		t.Fatalf("a code used twice: %d", code)
	}
	if code := trade("kcode_stale"); code != 400 {
		t.Fatalf("a code older than a minute: %d", code)
	}
}
