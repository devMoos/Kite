// Package sandbox confines file access to a workspace and runs commands safely.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Workspace is the root directory an agent may touch.
type Workspace struct {
	Root string // absolute, symlinks resolved
}

// NewWorkspace resolves and validates a workspace root.
func NewWorkspace(dir string) (*Workspace, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("workspace %s is not a directory", real)
	}
	if isDangerousRoot(real) {
		return nil, fmt.Errorf("refusing to use %s as a workspace: choose a project directory", real)
	}
	return &Workspace{Root: real}, nil
}

func isDangerousRoot(p string) bool {
	clean := filepath.Clean(p)
	if clean == filepath.VolumeName(clean)+string(filepath.Separator) {
		return true // / or C:\
	}
	if home, err := os.UserHomeDir(); err == nil {
		if h, err := filepath.EvalSymlinks(home); err == nil && samePath(h, clean) {
			return true
		}
	}
	return false
}

// ErrOutside is returned for paths that escape the workspace.
var ErrOutside = errors.New("path is outside the workspace")

// Resolve turns a user/model supplied path into an absolute path and reports
// whether it is inside the workspace. Symlinks are resolved for the longest
// existing prefix, so a link pointing out of the workspace is detected.
func (w *Workspace) Resolve(p string) (abs string, inside bool, err error) {
	if p == "" {
		p = "."
	}
	p = expandHome(p)
	if rooted, ok := driveRooted(runtime.GOOS, w.Root, p); ok {
		p = rooted
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(w.Root, p)
	}
	p = filepath.Clean(p)
	real, err := resolveExisting(p)
	if err != nil {
		return "", false, err
	}
	return real, w.Contains(real), nil
}

// Contains reports whether an absolute, cleaned path is inside the workspace.
func (w *Workspace) Contains(abs string) bool {
	rel, err := filepath.Rel(w.Root, abs)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.VolumeName(abs), filepath.VolumeName(w.Root)) {
			return false
		}
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// Rel returns a workspace-relative path for display, using forward slashes.
func (w *Workspace) Rel(abs string) string {
	rel, err := filepath.Rel(w.Root, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return abs
	}
	return filepath.ToSlash(rel)
}

// resolveExisting evaluates symlinks for the deepest existing ancestor and
// re-appends the remaining (not yet existing) components.
func resolveExisting(p string) (string, error) {
	var rest []string
	cur := p
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				real = filepath.Join(real, rest[i])
			}
			return filepath.Clean(real), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		rest = append(rest, filepath.Base(cur))
		cur = parent
	}
}

// driveRooted handles a Windows path that starts at the root of the current
// drive without naming it ("/tmp/out", "\\Windows"). Windows does not call it
// absolute, yet a shell writes it to the top of the drive, far from the
// workspace: joining it to the workspace would call an outside path inside.
func driveRooted(goos, root, p string) (string, bool) {
	if goos != "windows" || p == "" || (p[0] != '/' && p[0] != '\\') {
		return "", false
	}
	if len(p) > 1 && (p[1] == '/' || p[1] == '\\') {
		return "", false // UNC or device path: already absolute
	}
	vol := ""
	if len(root) >= 2 && root[1] == ':' {
		vol = root[:2]
	}
	return vol + p, true
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
