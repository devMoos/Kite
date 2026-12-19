package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// releaseKey signs the test releases; testKey sets it as the key Kite trusts.
var releaseKey = func() ed25519.PrivateKey {
	_, k, _ := ed25519.GenerateKey(nil)
	return k
}()

func trustTestKey(t *testing.T) {
	t.Helper()
	old := ReleaseKey
	ReleaseKey = base64.StdEncoding.EncodeToString(releaseKey.Public().(ed25519.PublicKey))
	t.Cleanup(func() { ReleaseKey = old })
}

func releaseServer(t *testing.T, asset string, body []byte, sum string) *httptest.Server {
	t.Helper()
	trustTestKey(t)
	sums := fmt.Sprintf("%s  %s\n%s  other_file\n", sum, asset, strings.Repeat("0", 64))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.2.3/checksums.txt":
			fmt.Fprint(w, sums)
		case "/v1.2.3/checksums.txt.sig":
			fmt.Fprint(w, base64.StdEncoding.EncodeToString(ed25519.Sign(releaseKey, []byte(sums))))
		case "/v1.2.3/" + asset:
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KITE_DOWNLOAD_URL", srv.URL)
	return srv
}

func TestInstallReplacesTheBinaryOnlyWhenTheChecksumMatches(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			asset := AssetName("1.2.3", goos, "amd64")
			newBin := []byte("new kite " + goos)
			h := sha256.Sum256(newBin)
			exe := filepath.Join(t.TempDir(), "kite")
			if err := os.WriteFile(exe, []byte("old kite"), 0o755); err != nil {
				t.Fatal(err)
			}

			// a wrong checksum changes nothing
			releaseServer(t, asset, newBin, strings.Repeat("a", 64))
			if _, err := install(context.Background(), "v1.2.3", exe, goos, "amd64"); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatalf("wrong checksum: %v", err)
			}
			if b, _ := os.ReadFile(exe); string(b) != "old kite" {
				t.Fatalf("binary changed after a failed check: %q", b)
			}

			releaseServer(t, asset, newBin, hex.EncodeToString(h[:]))
			if _, err := install(context.Background(), "1.2.3", exe, goos, "amd64"); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(exe); string(b) != string(newBin) {
				t.Fatalf("binary not replaced: %q", b)
			}
			if goos == "windows" {
				if b, _ := os.ReadFile(exe + ".old"); string(b) != "old kite" {
					t.Fatalf("old copy: %q", b)
				}
				CleanOld(exe)
				if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
					t.Fatal("old copy not removed")
				}
			}
			left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".kite-update-*"))
			if len(left) > 0 {
				t.Fatalf("temporary files left: %v", left)
			}
		})
	}
}

func TestInstallRefusesAMissingAssetAndManagedInstalls(t *testing.T) {
	releaseServer(t, "kite_v1.2.3_plan9_amd64", []byte("x"), strings.Repeat("b", 64))
	exe := filepath.Join(t.TempDir(), "kite")
	if _, err := install(context.Background(), "1.2.3", exe, "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "no kite_v1.2.3_linux_amd64") {
		t.Fatalf("missing asset: %v", err)
	}
	for exe, want := range map[string]string{
		"/opt/homebrew/Cellar/kite/0.2.0/bin/kite":                  "brew upgrade kite",
		`C:\Users\me\scoop\apps\kite\current\kite.exe`:              "scoop update kite",
		`C:\Users\me\AppData\Local\Microsoft\WinGet\Links\kite.exe`: "winget upgrade",
		"/usr/bin/kite": "apt upgrade kite",
		`C:\Program Files\WindowsApps\devMoos.Kite_0.3.0.0_x64__abc\kite.exe`: "Library > Get updates",
	} {
		if _, err := install(context.Background(), "1.2.3", exe, "linux", "amd64"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", exe, err)
		}
	}
	if m, _ := Manager(`C:\Users\me\AppData\Local\Programs\kite\kite.exe`); m != "" {
		t.Errorf("install-script location counted as managed by %s", m)
	}
}
