package tools

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// A shell command can change any file, and nothing in its text says which.
// So Kite looks at the workspace before and after the command and adopts the
// difference: the changed files get a diff, can be undone, and count as
// writes for the run's invariants, the same as a write made with a file tool.

const (
	treeMaxFiles   = 20000    // beyond this the workspace is not compared
	treeMaxContent = 32 << 20 // total bytes of file content kept for undo
	treeMaxFile    = 1 << 20  // files larger than this are compared, not kept
)

// cacheDirs are written by build and test tools as a side effect. Changes in
// them are not the task's work.
var cacheDirs = map[string]bool{
	".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true, ".tox": true, ".gradle": true, ".turbo": true,
	".parcel-cache": true, ".nyc_output": true, "coverage": true, ".kite": true, ".terraform": true, ".dart_tool": true,
}

type treeEntry struct {
	size    int64
	mod     time.Time
	content *string // nil: not kept (too large, binary, or over budget)
}

// TreeSnap is the state of the workspace's files at one moment.
type TreeSnap struct {
	files map[string]treeEntry
	// TooLarge: the workspace has more files than Kite compares.
	TooLarge bool
}

func walkTree(root string, fn func(abs string, info fs.FileInfo) bool) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (skipDirs[d.Name()] || cacheDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if !fn(p, info) {
			return filepath.SkipAll
		}
		return nil
	})
}

// SnapshotTree records the workspace's files. Content is kept, within a
// budget, for files not yet tracked, so that a change can be undone.
func (c *ChangeTracker) SnapshotTree() *TreeSnap {
	snap := &TreeSnap{files: map[string]treeEntry{}}
	c.mu.Lock()
	tracked := make(map[string]bool, len(c.orig))
	for abs := range c.orig {
		tracked[abs] = true
	}
	c.mu.Unlock()
	budget := treeMaxContent
	walkTree(c.ws.Root, func(abs string, info fs.FileInfo) bool {
		if len(snap.files) >= treeMaxFiles {
			snap.TooLarge = true
			return false
		}
		e := treeEntry{size: info.Size(), mod: info.ModTime()}
		if !tracked[abs] && info.Size() <= treeMaxFile && int(info.Size()) <= budget {
			if data, err := os.ReadFile(abs); err == nil && bytes.IndexByte(data[:min(len(data), 8000)], 0) < 0 {
				s := string(data)
				e.content = &s
				budget -= len(data)
			}
		}
		snap.files[abs] = e
		return true
	})
	return snap
}

// AdoptTree compares the workspace with an earlier snapshot. Files that were
// created, changed or deleted since become tracked changes. unkept lists
// changed files whose earlier content was not kept: they are reported, but
// cannot be shown as a diff or undone. Paths are relative to the workspace.
func (c *ChangeTracker) AdoptTree(before *TreeSnap) (changed, unkept []string) {
	if before == nil || before.TooLarge {
		return nil, nil
	}
	seen := map[string]bool{}
	type hit struct {
		abs  string
		orig *string
		kept bool
	}
	var hits []hit
	n := 0
	walkTree(c.ws.Root, func(abs string, info fs.FileInfo) bool {
		if n++; n > treeMaxFiles {
			return false
		}
		seen[abs] = true
		old, existed := before.files[abs]
		switch {
		case !existed:
			hits = append(hits, hit{abs: abs, orig: nil, kept: true}) // created
		case old.size != info.Size() || !old.mod.Equal(info.ModTime()):
			if old.content != nil {
				if data, err := os.ReadFile(abs); err == nil && string(data) == *old.content {
					return true // touched, not changed
				}
			}
			hits = append(hits, hit{abs: abs, orig: old.content, kept: old.content != nil})
		}
		return true
	})
	for abs, old := range before.files {
		if !seen[abs] {
			if _, err := os.Stat(abs); os.IsNotExist(err) {
				hits = append(hits, hit{abs: abs, orig: old.content, kept: old.content != nil}) // deleted
			}
		}
	}
	c.mu.Lock()
	for _, h := range hits {
		rel := filepath.ToSlash(c.ws.Rel(h.abs))
		if _, tracked := c.orig[h.abs]; tracked {
			changed = append(changed, rel) // already tracked: its first original stands
			continue
		}
		if !h.kept {
			unkept = append(unkept, rel)
			continue
		}
		c.orig[h.abs] = h.orig
		c.order = append(c.order, h.abs)
		changed = append(changed, rel)
	}
	if len(hits) > 0 {
		c.Version++
	}
	c.mu.Unlock()
	sort.Strings(changed)
	sort.Strings(unkept)
	return changed, unkept
}
