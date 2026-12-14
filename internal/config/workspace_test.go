package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// link makes a symbolic link, or skips the test where the machine does not
// let this user make one (Windows without the right).
func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
}

// A project whose .kite is a link to a folder inside the workspace loads,
// by a relative link and by an absolute one. A link out of the workspace is
// refused with an error that says so, and its target is not read.
func TestProjectFileThroughALink(t *testing.T) {
	const yaml = "verify:\n    - go test ./...\n"
	for _, absolute := range []bool{false, true} {
		ws := t.TempDir()
		shared := filepath.Join(ws, "shared")
		if err := os.MkdirAll(shared, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shared, "project.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		target := "shared"
		if absolute {
			target = shared
		}
		link(t, target, filepath.Join(ws, ".kite"))
		p, err := LoadProject(ws)
		if err != nil || len(p.Verify) != 1 || p.Verify[0] != "go test ./..." {
			t.Errorf("absolute=%v: %+v %v", absolute, p, err)
		}
		if !WorkspaceHas(ws, filepath.Join(".kite", "project.yaml")) {
			t.Errorf("absolute=%v: the project file is not found through the link", absolute)
		}
	}

	ws, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "project.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	link(t, outside, filepath.Join(ws, ".kite"))
	p, err := LoadProject(ws)
	if !errors.Is(err, ErrOutsideWorkspace) {
		t.Errorf("a link out of the workspace: %+v %v", p, err)
	}
	if WorkspaceHas(ws, filepath.Join(".kite", "project.yaml")) {
		t.Error("a file behind a link out of the workspace is reported as there")
	}
}

// A workspace that is missing is an empty project; one that is a file, or a
// name that climbs out, is not read.
func TestWorkspaceFileStaysInside(t *testing.T) {
	if p, err := LoadProject(filepath.Join(t.TempDir(), "nothing")); err != nil || len(p.Verify) != 0 {
		t.Errorf("a missing workspace: %+v %v", p, err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWorkspaceFile(file, "project.yaml"); err == nil {
		t.Error("a file was opened as a workspace")
	}
	if got := DetectVerify(file); got != nil {
		t.Errorf("checks detected in a file: %v", got)
	}
	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadWorkspaceFile(ws, filepath.Join("..", "a-file")); err == nil {
		t.Errorf("read outside the workspace: %q", data)
	}
	if WorkspaceHas(ws, filepath.Join("..", "a-file")) {
		t.Error("a name outside the workspace is reported as there")
	}
}
