package server

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Directories the @-mention search never descends into.
var mentionSkip = map[string]bool{
	"node_modules": true, "vendor": true, "dist": true, "build": true, "target": true,
	"__pycache__": true, "venv": true, "coverage": true, "out": true,
}

const (
	mentionLimit   = 20
	mentionMaxScan = 20000
)

// listFiles serves GET /files?workspace=/abs/path&q=text: up to 20 file paths,
// relative to the workspace, for the composer's @-mentions. It returns names
// only, never contents, and skips hidden files and dependency directories.
func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("workspace")
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if ws == "" || !filepath.IsAbs(ws) {
		writeErr(w, 400, "workspace must be an absolute path")
		return
	}
	if st, err := os.Stat(ws); err != nil || !st.IsDir() {
		writeErr(w, 400, "workspace does not exist or is not a directory")
		return
	}
	if err := s.checkWorkspace(ws); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"files": searchFiles(r, ws, q)})
}

func searchFiles(r *http.Request, ws, q string) []string {
	type hit struct {
		path  string
		score int
	}
	var hits []hit
	scanned := 0
	_ = filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if r.Context().Err() != nil {
			return fs.SkipAll
		}
		if err != nil || p == ws {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || (d.IsDir() && mentionSkip[name]) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if scanned++; scanned > mentionMaxScan {
			return fs.SkipAll
		}
		rel, err := filepath.Rel(ws, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if score, ok := mentionScore(strings.ToLower(rel), strings.ToLower(name), q); ok {
			hits = append(hits, hit{rel, score})
		}
		return nil
	})
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score
		}
		if len(hits[i].path) != len(hits[j].path) {
			return len(hits[i].path) < len(hits[j].path)
		}
		return hits[i].path < hits[j].path
	})
	out := make([]string, 0, mentionLimit)
	for i := 0; i < len(hits) && i < mentionLimit; i++ {
		out = append(out, hits[i].path)
	}
	return out
}

// mentionScore ranks a path for a query: lower is better. With no query,
// shallow files come first.
func mentionScore(rel, name, q string) (int, bool) {
	switch {
	case q == "":
		return strings.Count(rel, "/"), true
	case strings.HasPrefix(name, q):
		return 0, true
	case strings.Contains(name, q):
		return 1, true
	case strings.Contains(rel, q):
		return 2, true
	}
	// fuzzy: the query's letters appear in order
	i := 0
	for _, c := range rel {
		if i < len(q) && byte(c) == q[i] {
			i++
		}
	}
	if i == len(q) {
		return 3, true
	}
	return 0, false
}
