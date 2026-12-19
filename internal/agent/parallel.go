package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/diff"
	"github.com/devmoos/kite/internal/logic"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/store"
)

// Parallel writers: the intent compiler splits a change into independent
// edits ("parallel_edits", each with the files it owns and the edits it must
// wait for). Each edit runs in a writer subagent with its own context and its
// own copy of the workspace, limited by an only_write invariant to its files.
// Edits run in dependency waves (the critical path is the number of waves).
// After each wave Kite merges the writers' files back into the real workspace,
// one file at a time through the policy gate; a file changed by two writers is
// a conflict and is left to the lead agent.

const (
	maxCopyFiles = 20000
	maxCopyBytes = 256 << 20
)

var errTreeTooBig = errors.New("workspace too large to copy for parallel writers")

// Directories that are not copied: VCS data and caches.
var skipCopyDirs = map[string]bool{".git": true, ".hg": true, ".svn": true, "__pycache__": true, ".pytest_cache": true,
	".mypy_cache": true, ".ruff_cache": true, ".next": true, ".turbo": true, ".cache": true, "target": true}

// Dependency directories are shared by symlink instead of copied. A path
// through the link resolves outside the writer's workspace, so the policy
// gate refuses writes into it.
var linkCopyDirs = map[string]bool{"node_modules": true, ".venv": true, "venv": true}

// treeSnapshot maps a slash-separated relative path to the file's SHA-256.
type treeSnapshot map[string]string

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writerTmp is where writers' copies go when commands run in a machine:
// inside the workspace, the only part of the host a machine sees. Copies,
// snapshots and diffs skip it, and git ignores it.
const writerTmp = ".kite/tmp"

// writerDir makes the directory a writer works in. In a machine (container
// isolation) a copy in the system's temp directory would not be there, and
// the writer's commands would run against the lead's workspace instead.
func writerDir(root string, inBox bool) (string, error) {
	if !inBox {
		return os.MkdirTemp("", "kite-writer-")
	}
	tmp := filepath.Join(root, filepath.FromSlash(writerTmp))
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", err
	}
	_ = os.WriteFile(filepath.Join(tmp, ".gitignore"), []byte("*\n"), 0o600)
	return os.MkdirTemp(tmp, "writer-")
}

// walkTree visits the regular files of a workspace, skipping the directories
// above and writers' copies. onDir is called for each directory kept (and
// may link it instead).
func walkTree(root string, onDir func(rel, abs string, d fs.DirEntry) (skip bool, err error), onFile func(rel, abs string, info fs.FileInfo) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if skipCopyDirs[d.Name()] || filepath.ToSlash(rel) == writerTmp {
				return filepath.SkipDir
			}
			skip, err := onDir(rel, p, d)
			if err != nil {
				return err
			}
			if skip {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // symlinks and special files are not copied
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return onFile(filepath.ToSlash(rel), p, info)
	})
}

// copyTree copies a workspace into dst and returns the snapshot of what it copied.
func copyTree(src, dst string) (treeSnapshot, error) {
	snap := treeSnapshot{}
	var files int
	var size int64
	err := walkTree(src, func(rel, abs string, d fs.DirEntry) (bool, error) {
		target := filepath.Join(dst, rel)
		if linkCopyDirs[d.Name()] {
			_ = os.Symlink(abs, target) // best effort (Windows may refuse)
			return true, nil
		}
		info, err := d.Info()
		if err != nil {
			return false, err
		}
		return false, os.MkdirAll(target, info.Mode().Perm()|0o700)
	}, func(rel, abs string, info fs.FileInfo) error {
		files++
		size += info.Size()
		if files > maxCopyFiles || size > maxCopyBytes {
			return errTreeTooBig
		}
		in, err := os.Open(abs)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(filepath.Join(dst, filepath.FromSlash(rel)), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm()|0o600)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, h), in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		snap[rel] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return snap, err
}

// scanTree hashes the files of a tree with the same rules as copyTree.
func scanTree(root string) (treeSnapshot, error) {
	snap := treeSnapshot{}
	err := walkTree(root, func(rel, abs string, d fs.DirEntry) (bool, error) {
		return linkCopyDirs[d.Name()], nil
	}, func(rel, abs string, info fs.FileInfo) error {
		h, err := hashFile(abs)
		if err == nil {
			snap[rel] = h
		}
		return err
	})
	return snap, err
}

// changedFiles lists files created or modified, and files deleted, between two snapshots.
func changedFiles(before, after treeSnapshot) (changed, deleted []string) {
	for p, h := range after {
		if before[p] != h {
			changed = append(changed, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			deleted = append(deleted, p)
		}
	}
	sort.Strings(changed)
	sort.Strings(deleted)
	return changed, deleted
}

// editWaves orders edits by their dependencies: each wave holds the edits
// whose prerequisites are done. A dependency cycle runs the rest together.
func editWaves(edits []EditTask) [][]int {
	done := make([]bool, len(edits))
	var waves [][]int
	for left := len(edits); left > 0; {
		var wave []int
		for i, e := range edits {
			if done[i] {
				continue
			}
			ready := true
			for _, d := range e.After {
				if d >= 0 && d < len(edits) && !done[d] {
					ready = false
				}
			}
			if ready {
				wave = append(wave, i)
			}
		}
		if len(wave) == 0 {
			for i := range edits {
				if !done[i] {
					wave = append(wave, i)
				}
			}
		}
		for _, i := range wave {
			done[i] = true
		}
		left -= len(wave)
		waves = append(waves, wave)
	}
	return waves
}

type writerResult struct {
	Index   int
	Task    string
	Files   []string
	ID      string
	OK      bool
	Report  string
	Dir     string
	Snap    treeSnapshot
	Changed []string
	Deleted []string
	Cost    float64
	Steps   int
}

// MergeReport summarises one merge step.
type MergeReport struct {
	Wave      int             `json:"wave"`
	Merged    []MergedFile    `json:"merged"`
	Conflicts []MergeConflict `json:"conflicts"`
	Refused   []MergedFile    `json:"refused"`
}

// MergedFile is one file taken from a writer (or refused by the gate).
type MergedFile struct {
	Path    string `json:"path"`
	Writer  int    `json:"writer"`
	Deleted bool   `json:"deleted,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// MergeConflict is a file the lead agent must reconcile.
type MergeConflict struct {
	Path    string `json:"path"`
	Writers []int  `json:"writers"`
	Reason  string `json:"reason"`
	diffs   []string
}

// parallelEdits runs the spec's parallel edits and merges them into the
// workspace. It returns a note for the lead agent.
func (a *Agent) parallelEdits(ctx context.Context, input string, edits []EditTask) (string, error) {
	if a.opts.Subagent {
		return "", fmt.Errorf("subagents cannot spawn writers")
	}
	var parentInvs []string
	parentInvs = append(parentInvs, a.opts.Invariants...)
	if a.spec != nil {
		parentInvs = append(parentInvs, a.spec.Invariants...)
	}
	waves := editWaves(edits)
	var note strings.Builder
	note.WriteString("## Parallel edits (writer subagents in isolated copies, merged by Kite)\n")
	fmt.Fprintf(&note, "%d edits in %d wave(s). Merged files are already in the workspace. Review them, resolve the conflicts listed below, finish anything left, then let verification run.\n", len(edits), len(waves))
	for w, wave := range waves {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		results := make([]writerResult, len(wave))
		var wg sync.WaitGroup
		for k, i := range wave {
			wg.Add(1)
			go func(k, i int) {
				defer wg.Done()
				results[k] = a.runWriter(ctx, i, edits[i], input, parentInvs)
			}(k, i)
		}
		wg.Wait()
		rep := a.mergeWriters(ctx, w+1, results)
		for _, r := range results {
			if r.Dir != "" {
				_ = os.RemoveAll(r.Dir)
			}
		}
		a.emit("merge", map[string]any{"wave": rep.Wave, "merged": rep.Merged, "conflicts": rep.Conflicts, "refused": rep.Refused})

		fmt.Fprintf(&note, "\n### Wave %d\n", w+1)
		for _, r := range results {
			status := "finished"
			if !r.OK {
				status = "FAILED"
			}
			fmt.Fprintf(&note, "- Writer %d (%s): %s. %s\n", r.Index+1, r.Task, status, indentReport(r.Report))
		}
		for _, m := range rep.Merged {
			verb := "merged"
			if m.Deleted {
				verb = "deleted"
			}
			fmt.Fprintf(&note, "- %s `%s` from writer %d\n", verb, m.Path, m.Writer)
		}
		for _, m := range rep.Refused {
			fmt.Fprintf(&note, "- NOT merged `%s` from writer %d: %s\n", m.Path, m.Writer, m.Reason)
		}
		if len(rep.Conflicts) > 0 {
			note.WriteString("\n**Conflicts (not applied; reconcile these yourself):**\n")
			for _, c := range rep.Conflicts {
				fmt.Fprintf(&note, "- `%s`: %s\n", c.Path, c.Reason)
				for _, d := range c.diffs {
					note.WriteString("```diff\n" + truncateStr(d, 3000) + "\n```\n")
				}
			}
		}
	}
	return note.String(), nil
}

func indentReport(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(no report)"
	}
	return truncateStr(strings.ReplaceAll(s, "\n", " "), 600)
}

// runWriter runs one edit in a writer subagent working on a copy of the workspace.
func (a *Agent) runWriter(ctx context.Context, i int, e EditTask, input string, parentInvs []string) writerResult {
	r := writerResult{Index: i, Task: e.Task, Files: e.Files}
	fail := func(err error) writerResult {
		r.Report = "writer failed: " + err.Error()
		a.emit("subagent", map[string]any{"subagent": r.ID, "task": e.Task, "role": "writer", "event": "result", "ok": false, "result": r.Report})
		return r
	}
	dir, err := writerDir(a.ws.Root, a.env.Exec != nil && a.env.Exec.Isolation == sandbox.IsolationContainer)
	if err != nil {
		return fail(err)
	}
	r.Dir = dir
	r.Snap, err = copyTree(a.ws.Root, dir)
	if err != nil {
		return fail(err)
	}
	ws, err := sandbox.NewWorkspace(dir)
	if err != nil {
		return fail(err)
	}
	child := &store.Session{ParentID: a.sess.ID, Workspace: ws.Root, Mode: a.opts.Mode, Permission: policy.WorkspaceWrite, Title: "writer: " + titleFrom(e.Task)}
	if err := a.deps.Store.CreateSession(ctx, child); err != nil {
		return fail(err)
	}
	r.ID = child.ID
	deps := a.deps
	deps.Approver = nil
	deps.Sink = a.subagentSink(child.ID, e.Task, "writer")
	invs := append([]string(nil), parentInvs...)
	for _, g := range e.Files {
		invs = append(invs, "only_write:"+g)
	}
	sub, err := build(ctx, deps, child, ws, Options{Mode: a.opts.Mode, Subagent: true, Writer: true, NoCompile: true, NoVerify: true, NoPlugins: true, MaxSteps: 20, Foresight: "off", Invariants: invs}, a)
	if err != nil {
		return fail(err)
	}
	a.emit("subagent", map[string]any{"subagent": child.ID, "task": e.Task, "role": "writer", "event": "start", "files": e.Files})
	prompt := "You are a writer subagent. You work in an isolated copy of the project; Kite merges your file changes back when you finish.\n" +
		"Make exactly this change and nothing else:\n" + e.Task + "\n\n" +
		"You may write only files matching: " + strings.Join(e.Files, ", ") + ". Other writers change other parts of the project at the same time; Kite refuses writes elsewhere.\n" +
		"Read what you need, make the edits, then reply with a short summary (under 200 words) of what you changed and anything the lead agent must know.\n\n" +
		"For context, the user's whole request was:\n" + truncateStr(input, 4000)
	res, runErr := sub.Run(ctx, prompt)
	if res != nil {
		r.Report, r.Cost, r.Steps = strings.TrimSpace(res.Final), res.CostUSD, res.Steps
		// writers never verify themselves; the lead verifies the merged result
		r.OK = res.State == StateDone || res.State == StateUnverified
	}
	if runErr != nil && r.Report == "" {
		r.Report = runErr.Error()
	}
	after, err := scanTree(dir)
	if err != nil {
		r.OK = false
		r.Report += "\n(could not read the writer's copy: " + err.Error() + ")"
	} else {
		r.Changed, r.Deleted = changedFiles(r.Snap, after)
	}
	a.emit("subagent", map[string]any{"subagent": child.ID, "task": e.Task, "role": "writer", "event": "result", "ok": r.OK,
		"result": truncateStr(r.Report, 4000), "cost_usd": r.Cost, "steps": r.Steps, "files": append(append([]string{}, r.Changed...), r.Deleted...)})
	return r
}

// mergeWriters applies one wave's results to the workspace.
func (a *Agent) mergeWriters(ctx context.Context, wave int, results []writerResult) MergeReport {
	rep := MergeReport{Wave: wave, Merged: []MergedFile{}, Conflicts: []MergeConflict{}, Refused: []MergedFile{}}
	owners := map[string][]int{}
	var order []string
	for k, r := range results {
		for _, p := range append(append([]string(nil), r.Changed...), r.Deleted...) {
			if _, seen := owners[p]; !seen {
				order = append(order, p)
			}
			owners[p] = append(owners[p], k)
		}
	}
	for _, p := range order {
		ks := owners[p]
		abs, _, err := a.ws.Resolve(p)
		if err != nil {
			rep.Refused = append(rep.Refused, MergedFile{Path: p, Writer: results[ks[0]].Index + 1, Reason: err.Error()})
			continue
		}
		current, _ := os.ReadFile(abs)
		if len(ks) > 1 {
			c := MergeConflict{Path: p, Reason: "changed by more than one writer"}
			for _, k := range ks {
				r := results[k]
				c.Writers = append(c.Writers, r.Index+1)
				theirs, _ := os.ReadFile(filepath.Join(r.Dir, filepath.FromSlash(p)))
				c.diffs = append(c.diffs, fmt.Sprintf("# writer %d\n%s", r.Index+1, diff.Unified(p, string(current), string(theirs))))
			}
			rep.Conflicts = append(rep.Conflicts, c)
			continue
		}
		r := results[ks[0]]
		// A writer owns the files it was given and nothing else. Its own
		// only_write guard already refuses other writes made with the file
		// tools; this check also covers what a command changed in its copy.
		if !ownedBy(r.Files, p) {
			rep.Refused = append(rep.Refused, MergedFile{Path: p, Writer: r.Index + 1, Reason: "outside the files this writer was given (" + strings.Join(r.Files, ", ") + ")"})
			continue
		}
		// The workspace copy must still be what the writer started from.
		h, err := hashFile(abs)
		if err != nil {
			h = ""
		}
		if h != r.Snap[p] {
			theirs, _ := os.ReadFile(filepath.Join(r.Dir, filepath.FromSlash(p)))
			rep.Conflicts = append(rep.Conflicts, MergeConflict{Path: p, Writers: []int{r.Index + 1}, Reason: "the file changed in the workspace while the writer ran",
				diffs: []string{diff.Unified(p, string(current), string(theirs))}})
			continue
		}
		deleted := false
		for _, d := range r.Deleted {
			if d == p {
				deleted = true
			}
		}
		if ok, why := a.mergeFile(ctx, r, p, abs, deleted); ok {
			rep.Merged = append(rep.Merged, MergedFile{Path: p, Writer: r.Index + 1, Deleted: deleted})
		} else {
			rep.Refused = append(rep.Refused, MergedFile{Path: p, Writer: r.Index + 1, Deleted: deleted, Reason: why})
		}
	}
	return rep
}

// mergeFile copies one file from a writer's copy into the workspace through
// the policy gate, so it is audited, checked against the run's invariants,
// tracked for diff and undo, and recorded in the trajectory like any write.
func (a *Agent) mergeFile(ctx context.Context, r writerResult, rel, abs string, deleted bool) (bool, string) {
	id := store.NewID("mrg")
	summary := fmt.Sprintf("merge %s from writer %d", rel, r.Index+1)
	if deleted {
		summary = fmt.Sprintf("delete %s (writer %d)", rel, r.Index+1)
	}
	act := policy.Action{Tool: "merge", Kind: policy.KindWrite, Paths: []string{abs}, Summary: summary}
	facts := a.actionFacts(act)
	a.emit("tool_call", map[string]any{"id": id, "tool": "merge", "kind": act.Kind, "summary": summary, "args": fmt.Sprintf(`{"path":%q,"writer":%d}`, rel, r.Index+1),
		"paths": facts.paths, "outside_paths": facts.outside, "protected_paths": facts.protected})
	verdict, _, auditID := a.gate(ctx, id, "merge", act, facts)
	if verdict.Decision != policy.Allow {
		a.auditOutcome(auditID, "not executed")
		a.emit("tool_result", map[string]any{"id": id, "tool": "merge", "ok": false, "denied": true, "output": "DENIED: " + verdict.Reason})
		return false, verdict.Reason
	}
	a.env.Changes.Before(abs)
	var err error
	if deleted {
		err = os.Remove(abs)
		if os.IsNotExist(err) {
			err = nil
		}
	} else {
		src := filepath.Join(r.Dir, filepath.FromSlash(rel))
		var data []byte
		var info os.FileInfo
		if data, err = os.ReadFile(src); err == nil {
			if info, err = os.Stat(src); err == nil {
				if err = os.MkdirAll(filepath.Dir(abs), 0o755); err == nil {
					err = os.WriteFile(abs, data, info.Mode().Perm())
				}
			}
		}
	}
	outcome := "ok"
	if err != nil {
		outcome = "error: " + err.Error()
	}
	a.auditOutcome(auditID, outcome)
	a.emit("tool_result", map[string]any{"id": id, "tool": "merge", "ok": err == nil, "output": outcome})
	if err != nil {
		return false, err.Error()
	}
	for _, ch := range a.env.Changes.Changes() {
		if ch.Path == rel {
			a.emit("file_changed", map[string]any{"path": ch.Path, "added": ch.Added, "removed": ch.Removed, "diff": truncateStr(ch.Diff, 20000)})
		}
	}
	return true, ""
}

// ownedBy reports whether path matches one of the globs a writer was given.
// A writer given no globs owns nothing.
func ownedBy(globs []string, path string) bool {
	path = filepath.ToSlash(path)
	for _, g := range globs {
		if logic.Glob(strings.TrimSpace(g), path) {
			return true
		}
	}
	return false
}
