package update

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DefaultDownloadURL is where release files are served from; the version tag
// and the file name follow it. KITE_DOWNLOAD_URL overrides it.
const DefaultDownloadURL = "https://github.com/devmoos/kite/releases/download"

// ReleaseKey is the Ed25519 public key (base64 of its 32 bytes) whose
// signature on checksums.txt, in checksums.txt.sig, a release must carry.
// The release build sets it:
//
//	-ldflags "-X github.com/devmoos/kite/internal/update.ReleaseKey=<base64>"
//
// A hash in checksums.txt only says the file arrived as it was uploaded;
// the signature says who uploaded it. A build without a key cannot tell,
// and installs nothing.
var ReleaseKey = ""

// verifySums checks checksums.txt against its signature.
func verifySums(sums, sig []byte) error {
	if ReleaseKey == "" {
		return errors.New("this build of Kite has no release key to check the download with; install the new version by hand or with your package manager")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(ReleaseKey))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("the release key built into Kite is not valid")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(ed25519.PublicKey(key), sums, raw) {
		return errors.New("the signature of checksums.txt does not match the release key: nothing was installed")
	}
	return nil
}

// maxBinary bounds a download: a Kite binary is about 15 MB.
const maxBinary = 200 << 20

// AssetName is the release file for an operating system and architecture.
func AssetName(version, goos, goarch string) string {
	name := fmt.Sprintf("kite_v%s_%s_%s", strings.TrimPrefix(version, "v"), goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// Manager names the package manager that owns exe, or "" when Kite was
// installed by hand or by the install scripts. A managed binary must be
// updated through its manager, not replaced in place.
func Manager(exe string) (name, command string) {
	p := strings.ToLower(strings.ReplaceAll(exe, `\`, "/"))
	switch {
	case strings.Contains(p, "/windowsapps/"):
		return "the Microsoft Store", "the Store app (Library > Get updates); the Store also updates it by itself"
	case strings.Contains(p, "/cellar/") || strings.Contains(p, "/homebrew/") || strings.Contains(p, "/linuxbrew/"):
		return "Homebrew", "brew upgrade kite"
	case strings.Contains(p, "/scoop/apps/") || strings.Contains(p, "/scoop/shims/"):
		return "Scoop", "scoop update kite"
	case strings.Contains(p, "/winget/packages/") || strings.Contains(p, "/winget/links/"):
		return "winget", "winget upgrade devMoos.Kite"
	case strings.HasPrefix(p, "/usr/bin/"):
		return "the system package manager", "sudo apt upgrade kite  (or: sudo dnf upgrade kite)"
	}
	return "", ""
}

// Install downloads release version for this machine, checks it against the
// release's checksums.txt and puts it in place of exe. It returns the path it
// wrote. Nothing is changed when any step fails.
func Install(ctx context.Context, version, exe string) (string, error) {
	return install(ctx, version, exe, runtime.GOOS, runtime.GOARCH)
}

func install(ctx context.Context, version, exe, goos, goarch string) (string, error) {
	version = strings.TrimPrefix(version, "v")
	if version == "" {
		return "", errors.New("no release to install")
	}
	if m, cmd := Manager(exe); m != "" {
		return "", fmt.Errorf("Kite was installed with %s; update it with: %s", m, cmd)
	}
	base := os.Getenv("KITE_DOWNLOAD_URL")
	if base == "" {
		base = DefaultDownloadURL
	}
	base = strings.TrimRight(base, "/") + "/v" + version + "/"
	asset := AssetName(version, goos, goarch)

	sums, err := get(ctx, base+"checksums.txt", 1<<20)
	if err != nil {
		return "", fmt.Errorf("checksums: %w", err)
	}
	sig, err := get(ctx, base+"checksums.txt.sig", 4<<10)
	if err != nil {
		return "", fmt.Errorf("the release's checksums are not signed (%v): nothing was installed", err)
	}
	if err := verifySums(sums, sig); err != nil {
		return "", err
	}
	want := checksumFor(string(sums), asset)
	if want == "" {
		return "", fmt.Errorf("the release has no %s for this system", asset)
	}
	bin, err := get(ctx, base+asset, maxBinary)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	sum := sha256.Sum256(bin)
	if got := hex.EncodeToString(sum[:]); got != want {
		return "", fmt.Errorf("checksum mismatch for %s: the download was not installed", asset)
	}
	return exe, replace(exe, bin, goos)
}

// checksumFor finds a file's hash in sha256sum output.
func checksumFor(sums, file string) string {
	sc := bufio.NewScanner(strings.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == file && len(f[0]) == 64 {
			return strings.ToLower(f[0])
		}
	}
	return ""
}

func get(ctx context.Context, url string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kite")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than expected", url)
	}
	return b, nil
}

// replace writes bin next to exe and moves it over exe. A running program on
// Windows cannot be overwritten but can be renamed, so the old one is moved
// aside to exe.old first (CleanOld removes it on a later start).
func replace(exe string, bin []byte, goos string) error {
	dir := filepath.Dir(exe)
	mode := os.FileMode(0o755)
	if st, err := os.Stat(exe); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".kite-update-*")
	if err != nil {
		return fmt.Errorf("cannot write next to %s: %w", exe, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	if goos == "windows" {
		old := exe + ".old"
		_ = os.Remove(old)
		if err := os.Rename(exe, old); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.Rename(tmpName, exe); err != nil {
			_ = os.Rename(old, exe) // put the old one back
			return err
		}
		return nil
	}
	return os.Rename(tmpName, exe)
}

// CleanOld removes the copy a Windows update left beside exe.
func CleanOld(exe string) {
	if exe != "" {
		_ = os.Remove(exe + ".old")
	}
}
