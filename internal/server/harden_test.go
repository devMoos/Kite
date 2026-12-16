package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Wrong passwords sent all at once are counted like wrong passwords sent one
// after another: the count is taken before the password is checked.
func TestWrongPasswordsSentAtOnceAreLimited(t *testing.T) {
	s, st := accessServer(t)
	ctx := context.Background()
	k, _, err := st.CreateAPIKeyIn(ctx, "", "user:a@example.com", "password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPassword(ctx, k.ID, "a@example.com", "a long enough password"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := request(s, "POST", "/auth/password/login", "", map[string]any{"email": "a@example.com", "password": "wrong"})
			mu.Lock()
			codes[rec.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[401] > 10 || codes[429] < 30 {
		t.Fatalf("forty wrong passwords at once: %v (at most ten may be checked)", codes)
	}
	// the account is closed to guesses for a while, also with the right password
	if rec := request(s, "POST", "/auth/password/login", "", map[string]any{"email": "a@example.com", "password": "a long enough password"}); rec.Code != 429 {
		t.Fatalf("a sign-in right after the burst: %d", rec.Code)
	}
}

// A right password is not counted: signing in many times is not a lockout.
func TestRightPasswordsAreNotCounted(t *testing.T) {
	s, st := accessServer(t)
	ctx := context.Background()
	k, _, _ := st.CreateAPIKeyIn(ctx, "", "user:b@example.com", "password", "admin")
	if err := st.SetPassword(ctx, k.ID, "b@example.com", "a long enough password"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 14; i++ {
		if rec := request(s, "POST", "/auth/password/login", "", map[string]any{"email": "b@example.com", "password": "a long enough password"}); rec.Code != 200 {
			t.Fatalf("sign-in %d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

func TestAnswersCarryTheContentPolicy(t *testing.T) {
	s, _ := accessServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self' 'sha256-", "frame-ancestors 'none'", "object-src 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("%q is not in the content policy: %s", want, csp)
		}
	}
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") || rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers: %v", rec.Header())
	}
}

func TestLimiterForgetsKeysThatAreFullAgain(t *testing.T) {
	l := newLimiter(600)
	for i := 0; i < 5000; i++ {
		l.allow("k" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + string(rune('0'+i%10)) + strings.Repeat("y", i/100))
	}
	l.mu.Lock()
	l.prune(time.Now().Add(10 * time.Minute))
	n := len(l.buckets)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d keys are kept though every bucket is full again", n)
	}
}
