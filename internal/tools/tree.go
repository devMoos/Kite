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
// budget, so that a change can be undone or put back.
func (c *ChangeTracker) SnapshotTree() *TreeSnap {
	snap := &TreeSnap{files: map[string]treeEntry{}}
	budget := treeMaxContent
	walkTree(c.ws.Root, func(abs string, info fs.FileInfo) bool {
		if len(snap.files) >= treeMaxFiles {
			snap.TooLarge = true
			return false
		}
		e := treeEntry{size: info.Size(), mod: info.ModTime()}
		if info.Size() <= treeMaxFile && int(info.Size()) <= budget {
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

type treeHit struct {
	abs  string
	orig *string // content before; nil for a created file or one not kept
	kept bool    // the earlier state is known, so the change can be undone
	made bool    // the file did not exist before
}

// treeHits lists the files that differ from an earlier snapshot.
func (c *ChangeTracker) treeHits(before *TreeSnap) []treeHit {
	seen := map[string]bool{}
	var hits []treeHit
	n := 0
	walkTree(c.ws.Root, func(abs string, info fs.FileInfo) bool {
		if n++; n > treeMaxFiles {
			return false
		}
		seen[abs] = true
		old, existed := before.files[abs]
		switch {
		case !existed:
			hits = append(hits, treeHit{abs: abs, kept: true, made: true})
		case old.size != info.Size() || !old.mod.Equal(info.ModTime()):
			if old.content != nil {
				if data, err := os.ReadFile(abs); err == nil && string(data) == *old.content {
					return true // touched, not changed
				}
			}
			hits = append(hits, treeHit{abs: abs, orig: old.content, kept: old.content != nil})
		}
		return true
	})
	for abs, old := range before.files {
		if !seen[abs] {
			if _, err := os.Stat(abs); os.IsNotExist(err) {
				hits = append(hits, treeHit{abs: abs, orig: old.content, kept: old.content != nil}) // deleted
			}
		}
	}
	return hits
}

// TreeChanges lists the workspace-relative paths that differ from an earlier
// snapshot, without recording anything.
func (c *ChangeTracker) TreeChanges(before *TreeSnap) []string {
	if before == nil || before.TooLarge {
		return nil
	}
	var out []string
	for _, h := range c.treeHits(before) {
		out = append(out, filepath.ToSlash(c.ws.Rel(h.abs)))
	}
	sort.Strings(out)
	return out
}

// RevertTree puts the named files back to how the snapshot found them: a
// created file is removed, a changed or deleted one gets its content back.
// stuck lists the files whose earlier content was not kept.
func (c *ChangeTracker) RevertTree(before *TreeSnap, rels []string) (reverted, stuck []string) {
	if before == nil || before.TooLarge || len(rels) == 0 {
		return nil, nil
	}
	want := map[string]bool{}
	for _, r := range rels {
		want[r] = true
	}
	for _, h := range c.treeHits(before) {
		rel := filepath.ToSlash(c.ws.Rel(h.abs))
		if !want[rel] {
			continue
		}
		var err error
		switch {
		case h.made:
			err = os.Remove(h.abs)
		case h.orig != nil:
			if err = os.MkdirAll(filepath.Dir(h.abs), 0o755); err == nil {
				err = os.WriteFile(h.abs, []byte(*h.orig), 0o644)
			}
		default:
			stuck = append(stuck, rel)
			continue
		}
		if err != nil {
			stuck = append(stuck, rel)
			continue
		}
		reverted = append(reverted, rel)
	}
	sort.Strings(reverted)
	sort.Strings(stuck)
	return reverted, stuck
}

// ProtectedFiles lists up to max files of the workspace that isProtected
// names, skipping dependency and VCS directories.
func ProtectedFiles(root string, isProtected func(abs string) bool, max int) []string {
	var out []string
	n := 0
	walkTree(root, func(abs string, info fs.FileInfo) bool {
		if n++; n > treeMaxFiles || len(out) >= max {
			return false
		}
		if isProtected(abs) {
			out = append(out, abs)
		}
		return true
	})
	return out
}

// AdoptTree compares the workspace with an earlier snapshot. Files that were
// created, changed or deleted since become tracked changes. unkept lists
// changed files whose earlier content was not kept: they are reported, but
// cannot be shown as a diff or undone. Paths are relative to the workspace.
func (c *ChangeTracker) AdoptTree(before *TreeSnap) (changed, unkept []string) {
	if before == nil || before.TooLarge {
		return nil, nil
	}
	hits := c.treeHits(before)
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
