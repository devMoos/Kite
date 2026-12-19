package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientWithoutAKeySendsNoAuthorization(t *testing.T) {
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, ok := r.Header["Authorization"]
		auth = append(auth, fmt.Sprint(ok, v))
		switch r.URL.Path {
		case "/auth/password/login":
			fmt.Fprint(w, `{"token":"kses_1","email":"ann@example.com","role":"operator","hours":168}`)
		case "/auth/invite":
			fmt.Fprint(w, `{"kind":"invite","email":"bob@example.com","role":"viewer","min_password":12,"expires_at":"2026-12-20T10:00:00Z"}`)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	ctx := context.Background()
	in, err := c.SignIn(ctx, "ann@example.com", "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if in.Role != "operator" {
		t.Fatalf("role: %+v", in)
	}
	link, err := c.LinkInfo(ctx, "kinv_a")
	if err != nil {
		t.Fatal(err)
	}
	if link.MinPassword != 12 {
		t.Fatalf("min_password: %+v", link)
	}
	for _, a := range auth {
		if a != "false []" {
			t.Fatalf("Authorization sent without a key: %v", auth)
		}
	}
}
