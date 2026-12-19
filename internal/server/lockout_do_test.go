package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func requestFrom(s *Server, method, path, token, from string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.RemoteAddr = from
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// Wrong passwords from many addresses throttle the account, but its owner
// signing in from an address that has not failed gets in: anybody could
// otherwise lock anybody out. The guesser's own address stays limited, and
// the lockout is in the audit log.
func TestAccountLockoutSparesACleanAddress(t *testing.T) {
	s, st := accessServer(t)
	ctx := context.Background()
	k, _, _ := st.CreateAPIKeyIn(ctx, "", "user:v@example.com", "password", "admin")
	if err := st.SetPassword(ctx, k.ID, "v@example.com", "a long enough password"); err != nil {
		t.Fatal(err)
	}
	wrong := map[string]any{"email": "v@example.com", "password": "wrong"}
	right := map[string]any{"email": "v@example.com", "password": "a long enough password"}
	for i := 0; i < 10; i++ {
		requestFrom(s, "POST", "/auth/password/login", "", "198.51.100."+string(rune('1'+i))+":1", wrong)
	}
	if rec := requestFrom(s, "POST", "/auth/password/login", "", "198.51.100.1:1", right); rec.Code != 429 {
		t.Errorf("the guesser's address: %d", rec.Code)
	}
	if rec := requestFrom(s, "POST", "/auth/password/login", "", "203.0.113.50:1", right); rec.Code != 200 {
		t.Fatalf("the owner from a clean address: %d %s", rec.Code, rec.Body)
	}
	audit, _ := st.ListAudit(ctx, "", 200)
	found := false
	for _, a := range audit {
		found = found || strings.Contains(a.Reason, "locked out")
	}
	if !found {
		t.Error("the lockout is not in the audit log")
	}
}

// An admin can unlock an account at once, over HTTP and with the CLI's
// request in the database.
func TestUnlockForgetsWrongPasswords(t *testing.T) {
	s, st := accessServer(t)
	ctx := context.Background()
	k, _, _ := st.CreateAPIKeyIn(ctx, "", "user:u@example.com", "password", "admin")
	_ = st.SetPassword(ctx, k.ID, "u@example.com", "a long enough password")
	_, admin, _ := st.CreateAPIKeyIn(ctx, "", "admin", "", "admin")
	lock := func() {
		for i := 0; i < 12; i++ {
			requestFrom(s, "POST", "/auth/password/login", "", "198.51.100.7:1", map[string]any{"email": "u@example.com", "password": "wrong"})
		}
	}
	right := map[string]any{"email": "u@example.com", "password": "a long enough password"}
	lock()
	if rec := requestFrom(s, "POST", "/users/"+k.ID+"/unlock", admin, "127.0.0.1:1", nil); rec.Code != 200 {
		t.Fatalf("unlock: %d %s", rec.Code, rec.Body)
	}
	s.failed.forget("ip:198.51.100.7")
	if rec := requestFrom(s, "POST", "/auth/password/login", "", "198.51.100.7:1", right); rec.Code != 200 {
		t.Fatalf("after unlock: %d %s", rec.Code, rec.Body)
	}
	lock()
	s.failed.forget("ip:198.51.100.7")
	if err := st.RequestUnlock(ctx, "U@example.com"); err != nil {
		t.Fatal(err)
	}
	if rec := requestFrom(s, "POST", "/auth/password/login", "", "198.51.100.7:1", right); rec.Code != 200 {
		t.Fatalf("after kite users unlock: %d %s", rec.Code, rec.Body)
	}
}

// A valid key is let in from an address that is locked out for bad keys;
// the bad keys from there are still refused with 429.
func TestValidKeyPassesAnAddressLockout(t *testing.T) {
	s, st := accessServer(t)
	_, key, _ := st.CreateAPIKey(context.Background(), "a")
	for i := 0; i < 40; i++ {
		request(s, "GET", "/sessions", "kite_wrong", nil)
	}
	if got := request(s, "GET", "/sessions", "kite_wrong", nil).Code; got != 429 {
		t.Fatalf("a bad key from a locked address: %d", got)
	}
	if got := request(s, "GET", "/sessions", key, nil).Code; got != 200 {
		t.Fatalf("a valid key from a locked address: %d", got)
	}
}
