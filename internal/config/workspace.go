package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrOutsideWorkspace is returned for a file of a project that is a link to
// somewhere outside the workspace. Kite does not read through such a link:
// a repository must not be able to pull a file of the machine into a prompt.
var ErrOutsideWorkspace = errors.New("is a link that points outside the workspace")

// openWorkspace opens a workspace as a root, so that a name is only ever
// looked up inside it.
func openWorkspace(workspace string) (*os.Root, error) {
	if workspace == "" {
		workspace = "."
	}
	return os.OpenRoot(workspace)
}

// ResolveInWorkspace follows the links on the way to rel and returns the
// name, relative to the workspace, of what they lead to. A link may be
// relative or absolute, as long as it stays inside the workspace; one that
// leaves it gives ErrOutsideWorkspace. A name that does not exist is
// returned as far as it could be resolved.
func ResolveInWorkspace(root *os.Root, workspace, rel string) (string, error) {
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	rel = filepath.Clean(rel)
	for hops := 0; hops < 32; hops++ {
		parts := strings.Split(rel, string(filepath.Separator))
		cur, moved := "", false
		for i, part := range parts {
			next := filepath.Join(cur, part)
			info, err := root.Lstat(next)
			if err != nil {
				// nothing there (or nothing to follow): the rest is plain
				return rel, nil
			}
			if info.Mode()&fs.ModeSymlink == 0 {
				cur = next
				continue
			}
			target, err := root.Readlink(next)
			if err != nil {
				return "", err
			}
			var to string
			if filepath.IsAbs(target) {
				to, err = filepath.Rel(abs, target)
				if err != nil {
					return "", fmt.Errorf("%s %w", filepath.ToSlash(next), ErrOutsideWorkspace)
				}
			} else {
				to = filepath.Join(cur, target)
			}
			to = filepath.Clean(to)
			if to == ".." || strings.HasPrefix(to, ".."+string(filepath.Separator)) || filepath.IsAbs(to) {
				return "", fmt.Errorf("%s %w", filepath.ToSlash(next), ErrOutsideWorkspace)
			}
			rel = filepath.Join(append([]string{to}, parts[i+1:]...)...)
			moved = true
			break
		}
		if !moved {
			return rel, nil
		}
	}
	return "", fmt.Errorf("%s: too many links", filepath.ToSlash(rel))
}

// ReadWorkspaceFile reads a file of a project by its name relative to the
// workspace. The workspace is opened as a root, so the read cannot leave
// it; a link that stays inside the workspace is followed.
func ReadWorkspaceFile(workspace, rel string) ([]byte, error) {
	root, err := openWorkspace(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := root.ReadFile(rel)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return data, err
	}
	// the root refuses an absolute link even when it stays inside: follow
	// the links by hand and read what they lead to
	resolved, rerr := ResolveInWorkspace(root, workspace, rel)
	if rerr != nil {
		return nil, rerr
	}
	if resolved == filepath.Clean(rel) {
		return nil, err
	}
	return root.ReadFile(resolved)
}

// WorkspaceHas reports whether a name exists inside the workspace.
func WorkspaceHas(workspace, rel string) bool {
	root, err := openWorkspace(workspace)
	if err != nil {
		return false
	}
	defer root.Close()
	if _, err := root.Stat(rel); err == nil {
		return true
	}
	resolved, err := ResolveInWorkspace(root, workspace, rel)
	if err != nil {
		return false
	}
	_, err = root.Stat(resolved)
	return err == nil
}

// WorkspaceGlob lists the names in one folder of the workspace that match a
// pattern, relative to the workspace.
func WorkspaceGlob(workspace, dir, pattern string) []string {
	root, err := openWorkspace(workspace)
	if err != nil {
		return nil
	}
	defer root.Close()
	found, _ := fs.Glob(root.FS(), filepath.ToSlash(filepath.Join(dir, pattern)))
	return found
}
