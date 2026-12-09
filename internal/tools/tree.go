package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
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

// TreeMaxSpool is how many bytes of guarded files (too large or binary for
// the in-memory snapshot) are copied aside so that a forbidden change to them
// can be put back.
var TreeMaxSpool int64 = 2 << 30

// cacheDirs are written by build and test tools as a side effect. Changes in
// them are not the task's work.
var cacheDirs = map[string]bool{
	".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true, ".tox": true, ".gradle": true, ".turbo": true,
	".parcel-cache": true, ".nyc_output": true, "coverage": true, ".kite": true, ".terraform": true, ".dart_tool": true,
}

type treeEntry struct {
	size    int64
	mod     time.Time
	mode    fs.FileMode
	content *string // nil: not kept (too large, binary, or over budget)
	spool   string  // a copy on disk, for a guarded file whose content is not kept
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
func (c *ChangeTracker) SnapshotTree() *TreeSnap { return c.SnapshotTreeGuarded(nil, "") }

// SnapshotTreeGuarded is SnapshotTree for a run with files that must not
// change: a guarded file whose content does not fit the snapshot (large, or
// binary) is copied into spool, so that it can be put back all the same.
// Copies are reused for as long as the file stays the same.
func (c *ChangeTracker) SnapshotTreeGuarded(guarded func(rel string) bool, spool string) *TreeSnap {
	snap := &TreeSnap{files: map[string]treeEntry{}}
	budget := treeMaxContent
	spoolLeft := TreeMaxSpool
	walkTree(c.ws.Root, func(abs string, info fs.FileInfo) bool {
		if len(snap.files) >= treeMaxFiles {
			snap.TooLarge = true
			return false
		}
		e := treeEntry{size: info.Size(), mod: info.ModTime(), mode: info.Mode().Perm()}
		if info.Size() <= treeMaxFile && int(info.Size()) <= budget {
			if data, err := os.ReadFile(abs); err == nil && bytes.IndexByte(data[:min(len(data), 8000)], 0) < 0 {
				s := string(data)
				e.content = &s
				budget -= len(data)
			}
		}
		if e.content == nil && guarded != nil && spool != "" && info.Size() <= spoolLeft && guarded(filepath.ToSlash(c.ws.Rel(abs))) {
			if copyPath, err := c.spoolFile(spool, abs, info); err == nil {
				e.spool = copyPath
				spoolLeft -= info.Size()
			}
		}
		snap.files[abs] = e
		return true
	})
	return snap
}

// spoolFile copies abs into the spool directory, or returns the copy made
// earlier when the file has not changed since.
func (c *ChangeTracker) spoolFile(spool, abs string, info fs.FileInfo) (string, error) {
	sum := sha256.Sum256([]byte(abs))
	dst := filepath.Join(spool, hex.EncodeToString(sum[:12]))
	stamp := info.ModTime().String() + "/" + info.Mode().String()
	c.mu.Lock()
	if c.spooled == nil {
		c.spooled = map[string]string{}
	}
	fresh := c.spooled[abs] == stamp
	c.mu.Unlock()
	if st, err := os.Stat(dst); fresh && err == nil && st.Size() == info.Size() {
		return dst, nil
	}
	if err := os.MkdirAll(spool, 0o700); err != nil {
		return "", err
	}
	if err := copyFile(abs, dst, 0o600); err != nil {
		os.Remove(dst)
		return "", err
	}
	// the file may have changed while it was read; then the copy is not its state
	if now, err := os.Stat(abs); err != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
		os.Remove(dst)
		return "", os.ErrInvalid
	}
	c.mu.Lock()
	c.spooled[abs] = stamp
	c.mu.Unlock()
	return dst, nil
}

// copyFile writes src's bytes to dst, replacing it. Where the filesystem can
// share the data (a reflink) nothing is copied.
func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".kite-tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if !cloneFile(out, in) {
		_, err = io.Copy(out, in)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

type treeHit struct {
	abs   string
	orig  *string // content before; nil for a created file or one not kept
	kept  bool    // the earlier content is in memory, so the change can be undone
	made  bool    // the file did not exist before
	spool string  // a copy of the earlier file on disk
	mode  fs.FileMode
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
			if old.content == nil && old.spool != "" && old.size == info.Size() && sameFile(abs, old.spool) {
				return true // touched, not changed
			}
			hits = append(hits, treeHit{abs: abs, orig: old.content, kept: old.content != nil, spool: old.spool, mode: old.mode})
		}
		return true
	})
	for abs, old := range before.files {
		if !seen[abs] {
			if _, err := os.Stat(abs); os.IsNotExist(err) {
				hits = append(hits, treeHit{abs: abs, orig: old.content, kept: old.content != nil, spool: old.spool, mode: old.mode}) // deleted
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
// created file is removed, a changed or deleted one gets its content back,
// from the snapshot or from the copy set aside for it. stuck lists the files
// whose earlier content was not kept.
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
			mode := h.mode
			if mode == 0 {
				mode = 0o644
			}
			if err = os.MkdirAll(filepath.Dir(h.abs), 0o755); err == nil {
				if err = os.WriteFile(h.abs, []byte(*h.orig), mode); err == nil {
					err = os.Chmod(h.abs, mode)
				}
			}
		case h.spool != "":
			if err = os.MkdirAll(filepath.Dir(h.abs), 0o755); err == nil {
				err = copyFile(h.spool, h.abs, h.mode)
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

// sameFile reports whether two files hold the same bytes.
func sameFile(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false
		}
		if ea != nil || eb != nil {
			return ea != nil && eb != nil
		}
	}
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
