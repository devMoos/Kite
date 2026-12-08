// Package update checks whether a newer Kite release exists. It makes one
// plain GET to the releases API at most once a day and sends nothing else.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultURL is the releases endpoint. KITE_UPDATE_URL overrides it.
const DefaultURL = "https://api.github.com/repos/devmoos/kite/releases/latest"

// Info is the result of a check.
type Info struct {
	Current   string    `json:"current"`
	Latest    string    `json:"latest"`
	Available bool      `json:"available"`
	URL       string    `json:"url,omitempty"`
	Notes     string    `json:"notes,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error,omitempty"`
}

// Newer reports whether version a is newer than b. Versions are compared by
// their numeric parts; with equal numbers a release is newer than a
// pre-release such as 1.2.0-dev.
func Newer(a, b string) bool {
	an, apre := parse(a)
	bn, bpre := parse(b)
	for i := 0; i < 3; i++ {
		if an[i] != bn[i] {
			return an[i] > bn[i]
		}
	}
	return !apre && bpre
}

func parse(v string) (n [3]int, pre bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		pre = v[i] == '-'
		v = v[:i]
	}
	for i, p := range strings.SplitN(v, ".", 3) {
		n[i], _ = strconv.Atoi(p)
	}
	return n, pre
}

// Check returns the newest release, using a cache in dir that is at most
// maxAge old (0 forces a request). A failed request returns the cached value,
// or Info with Error set; it is never fatal.
func Check(ctx context.Context, dir, current string, maxAge time.Duration) Info {
	cache := filepath.Join(dir, "update.json")
	var cached Info
	if b, err := os.ReadFile(cache); err == nil {
		_ = json.Unmarshal(b, &cached)
	}
	fill := func(i Info) Info {
		i.Current = current
		i.Available = i.Latest != "" && Newer(i.Latest, current)
		return i
	}
	if maxAge > 0 && !cached.CheckedAt.IsZero() && time.Since(cached.CheckedAt) < maxAge {
		return fill(cached)
	}
	url := os.Getenv("KITE_UPDATE_URL")
	if url == "" {
		url = DefaultURL
	}
	info, err := fetch(ctx, url)
	if err != nil {
		cached.Error = err.Error()
		if cached.CheckedAt.IsZero() {
			cached.CheckedAt = time.Now().UTC()
		}
		return fill(cached)
	}
	if b, err := json.Marshal(info); err == nil {
		_ = os.WriteFile(cache, b, 0o600)
	}
	return fill(info)
}

func fetch(ctx context.Context, url string) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Info{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kite")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Info{}, err
	}
	defer resp.Body.Close()
	now := time.Now().UTC()
	if resp.StatusCode == http.StatusNotFound { // no release published yet
		return Info{CheckedAt: now}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return Info{}, fmt.Errorf("release check: HTTP %d", resp.StatusCode)
	}
	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return Info{}, err
	}
	notes := strings.TrimSpace(rel.Body)
	if len(notes) > 600 {
		notes = notes[:600] + "…"
	}
	return Info{Latest: strings.TrimPrefix(rel.TagName, "v"), URL: rel.HTMLURL, Notes: notes, CheckedAt: now}, nil
}
