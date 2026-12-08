package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.2.0", "0.1.0-dev", true}, {"v0.1.0", "0.1.0-dev", true}, {"0.1.0", "0.1.0", false}, {"0.1.0-dev", "0.1.0", false}, {"1.0.0", "0.9.9", true}, {"0.1.9", "0.1.10", false}} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestCheckUsesCacheAndSurvivesErrors(t *testing.T) {
	hits := 0
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if fail {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte(`{"tag_name":"v0.3.0","html_url":"https://example.test/r","body":"Faster."}`))
	}))
	defer srv.Close()
	t.Setenv("KITE_UPDATE_URL", srv.URL)
	dir := t.TempDir()
	ctx := context.Background()
	i := Check(ctx, dir, "0.1.0-dev", time.Hour)
	if !i.Available || i.Latest != "0.3.0" || i.Notes != "Faster." {
		t.Fatalf("first check: %+v", i)
	}
	if i = Check(ctx, dir, "0.3.0", time.Hour); i.Available || hits != 1 {
		t.Fatalf("cached check: %+v hits %d", i, hits)
	}
	fail = true
	if i = Check(ctx, dir, "0.1.0", 0); !i.Available || i.Error == "" || hits != 2 {
		t.Fatalf("failed refresh keeps the cached release: %+v hits %d", i, hits)
	}
}
