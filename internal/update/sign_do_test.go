package update

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checksums.txt without a signature, or with one of another key, installs
// nothing, and neither does a build that has no key to check with.
func TestUnsignedChecksumsAreRefused(t *testing.T) {
	asset := AssetName("1.2.3", "linux", "amd64")
	bin := []byte("new kite")
	_, other, _ := ed25519.GenerateKey(nil)
	for name, sig := range map[string]func(sums string) string{
		"unsigned":  nil,
		"other key": func(sums string) string { return base64.StdEncoding.EncodeToString(ed25519.Sign(other, []byte(sums))) },
	} {
		t.Run(name, func(t *testing.T) {
			trustTestKey(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sums := "x  " + asset + "\n"
				switch {
				case strings.HasSuffix(r.URL.Path, "/checksums.txt"):
					fmt.Fprint(w, sums)
				case strings.HasSuffix(r.URL.Path, "/checksums.txt.sig") && sig != nil:
					fmt.Fprint(w, sig(sums))
				case strings.HasSuffix(r.URL.Path, asset):
					_, _ = w.Write(bin)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			t.Setenv("KITE_DOWNLOAD_URL", srv.URL)
			exe := filepath.Join(t.TempDir(), "kite")
			_ = os.WriteFile(exe, []byte("old kite"), 0o755)
			if _, err := install(context.Background(), "1.2.3", exe, "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "nothing was installed") {
				t.Fatalf("installed from %s checksums: %v", name, err)
			}
			if b, _ := os.ReadFile(exe); string(b) != "old kite" {
				t.Fatal("the binary was replaced")
			}
		})
	}
	ReleaseKey = ""
	if err := verifySums([]byte("x"), []byte("y")); err == nil || !strings.Contains(err.Error(), "no release key") {
		t.Fatalf("a build without a key: %v", err)
	}
}
