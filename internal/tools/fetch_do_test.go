package tools

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A fetch the policy approved for a public name does not connect to this
// machine, whatever the name resolves to when it connects.
func TestPublicFetchDoesNotConnectToThisMachine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("inside")) }))
	defer srv.Close()
	_, err := publicOnly(&http.Client{}).Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "local network") {
		t.Fatalf("a public-only fetch reached %s: %v", srv.URL, err)
	}
}
