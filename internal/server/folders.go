package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/sandbox"
)

// ---------- choosing a project folder ----------
//
// The dashboard picks a project with the system's own folder dialog when it
// runs on the same computer, and with a folder browser over the workspace
// roots everywhere. Only folders inside the roots are listed or accepted.

// projectMarkers tell a project folder from any other.
var projectMarkers = []string{".git", "go.mod", "package.json", "pyproject.toml", "requirements.txt", "Cargo.toml", "pom.xml", "build.gradle", "composer.json", "Gemfile", "Makefile", "CMakeLists.txt", "deno.json", ".sln", "index.html"}

// skipDirs are never worth opening as a project or browsing into.
var skipDirs = map[string]bool{"node_modules": true, "$recycle.bin": true, "system volume information": true, "appdata": true, "__pycache__": true, "venv": true, ".venv": true, "target": true, "dist": true, "build": true,
	// Windows and macOS home folders that never hold code
	"contacts": true, "favorites": true, "links": true, "searches": true, "saved games": true, "3d objects": true, "music": true, "videos": true, "pictures": true, "movies": true, "library": true, "applications": true}

type folderRow struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Project bool   `json:"project"`
}

// inRoot finds the workspace root holding dir and dir's path inside it.
func (s *Server) inRoot(dir string) (root, rel string, err error) {
	if err := s.checkWorkspace(dir); err != nil {
		return "", "", err
	}
	real := filepath.Clean(dir)
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	for _, root := range s.workspaceRoots() {
		if rel, err := filepath.Rel(root, real); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return root, rel, nil
		}
	}
	return "", "", errors.New("outside the workspace roots")
}

func isProject(r *os.Root, rel string) bool {
	for _, m := range projectMarkers {
		if _, err := r.Stat(filepath.Join(rel, m)); err == nil {
			return true
		}
	}
	return false
}

// listFolders answers GET /folders?path=: the folders in a directory inside
// the workspace roots, or the roots and familiar places without a path.
func (s *Server) listFolders(w http.ResponseWriter, r *http.Request) {
	roots := s.workspaceRoots()
	dir := strings.TrimSpace(r.URL.Query().Get("path"))
	places := []folderRow{}
	for _, root := range roots {
		places = append(places, folderRow{Name: filepath.Base(root), Path: root})
		for _, sub := range []string{"Desktop", "Documents", "Projects", "projects", "code", "dev", "src", "repos", "source\\repos", "go/src", "OneDrive\\Desktop", "OneDrive\\Documents"} {
			p := filepath.Join(root, filepath.FromSlash(sub))
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				places = append(places, folderRow{Name: strings.ReplaceAll(filepath.ToSlash(sub), "/", " / "), Path: p})
			}
		}
	}
	if dir == "" {
		if len(roots) == 0 {
			writeJSON(w, 200, map[string]any{"path": "", "dirs": []folderRow{}, "places": places, "can_pick": s.canPickFolder(r)})
			return
		}
		dir = roots[0]
	}
	root, rel, err := s.inRoot(dir)
	if err != nil {
		writeErr(w, 403, err.Error())
		return
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rt.Close()
	f, err := rt.Open(rel)
	if err != nil {
		writeErr(w, 404, "the folder cannot be opened")
		return
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		writeErr(w, 404, "the folder cannot be read")
		return
	}
	full := filepath.Join(root, rel)
	dirs := []folderRow{}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || skipDirs[strings.ToLower(name)] {
			continue
		}
		isDir := e.IsDir()
		if !isDir && e.Type()&os.ModeSymlink != 0 {
			if st, err := rt.Stat(filepath.Join(rel, name)); err == nil {
				isDir = st.IsDir()
			}
		}
		if !isDir {
			continue
		}
		dirs = append(dirs, folderRow{Name: name, Path: filepath.Join(full, name), Project: isProject(rt, filepath.Join(rel, name))})
		if len(dirs) >= 1000 {
			break
		}
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i].Project != dirs[j].Project {
			return dirs[i].Project
		}
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})
	parent := ""
	if rel != "." && rel != "" {
		parent = filepath.Dir(full)
	}
	writeJSON(w, 200, map[string]any{"path": full, "parent": parent, "project": isProject(rt, rel), "dirs": dirs, "places": places, "can_pick": s.canPickFolder(r)})
}

// folderDialog opens the system's folder dialog on the desktop of the user
// Kite runs as; nil when this system has none Kite knows.
var folderDialog = func(ctx context.Context, start string) (*exec.Cmd, func(out string) string) {
	switch runtime.GOOS {
	case "windows":
		ps := `$ErrorActionPreference='Stop'
Add-Type -TypeDefinition @"
using System; using System.Runtime.InteropServices;
public static class KitePick {
  [ComImport, Guid("DC1C5A9C-E88A-4dde-A5A1-60F82A20AEF7")] class FileOpenDialog {}
  [ComImport, Guid("42f85136-db7e-439c-85f1-e4075d135fc8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileOpenDialog {
    [PreserveSig] int Show(IntPtr parent); void SetFileTypes(); void SetFileTypeIndex(uint i); void GetFileTypeIndex(out uint i);
    void Advise(); void Unadvise(); void SetOptions(uint fos); void GetOptions(out uint fos);
    void SetDefaultFolder(IShellItem si); void SetFolder(IShellItem si); void GetFolder(out IShellItem si); void GetCurrentSelection(out IShellItem si);
    void SetFileName([MarshalAs(UnmanagedType.LPWStr)] string n); void GetFileName(out IntPtr n); void SetTitle([MarshalAs(UnmanagedType.LPWStr)] string t);
    void SetOkButtonLabel([MarshalAs(UnmanagedType.LPWStr)] string t); void SetFileNameLabel(string l); void GetResult(out IShellItem si);
  }
  [ComImport, Guid("43826D1E-E718-42EE-BC55-A1E261C37BFE"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IShellItem { void BindToHandler(); void GetParent(); void GetDisplayName(uint sigdn, [MarshalAs(UnmanagedType.LPWStr)] out string name); }
  [DllImport("shell32.dll", CharSet=CharSet.Unicode, PreserveSig=false)]
  static extern void SHCreateItemFromParsingName(string path, IntPtr pbc, [MarshalAs(UnmanagedType.LPStruct)] Guid riid, out IShellItem si);
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  public static string Pick(string start) {
    var d = (IFileOpenDialog)new FileOpenDialog();
    d.SetOptions(0x20 | 0x40 | 0x800); // pick folders, file system only, path must exist
    d.SetTitle("Choose a project folder for Kite");
    d.SetOkButtonLabel("Use this folder");
    if (!string.IsNullOrEmpty(start)) { try { IShellItem f; SHCreateItemFromParsingName(start, IntPtr.Zero, typeof(IShellItem).GUID, out f); d.SetFolder(f); } catch {} }
    if (d.Show(GetForegroundWindow()) != 0) return "";
    IShellItem r; d.GetResult(out r); string p; r.GetDisplayName(0x80058000, out p); return p;
  }
}
"@
[Console]::OutputEncoding = [Text.Encoding]::UTF8
[KitePick]::Pick($env:KITE_PICK_START)`
		cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-STA", "-Command", ps)
		cmd.Env = append(os.Environ(), "KITE_PICK_START="+start)
		sandbox.NoWindow(cmd)
		return cmd, strings.TrimSpace
	case "darwin":
		script := `POSIX path of (choose folder with prompt "Choose a project folder for Kite")`
		return exec.CommandContext(ctx, "osascript", "-e", script), func(out string) string {
			return strings.TrimRight(strings.TrimSpace(out), "/")
		}
	default:
		if p, err := exec.LookPath("zenity"); err == nil && os.Getenv("DISPLAY")+os.Getenv("WAYLAND_DISPLAY") != "" {
			return exec.CommandContext(ctx, p, "--file-selection", "--directory", "--title=Choose a project folder for Kite", "--filename="+start+"/"), strings.TrimSpace
		}
		if p, err := exec.LookPath("kdialog"); err == nil && os.Getenv("DISPLAY")+os.Getenv("WAYLAND_DISPLAY") != "" {
			return exec.CommandContext(ctx, p, "--getexistingdirectory", start), strings.TrimSpace
		}
	}
	return nil, nil
}

// canPickFolder: the dialog opens on this computer's screen, so only a
// request from this computer may open it.
func (s *Server) canPickFolder(r *http.Request) bool {
	if !s.localRequest(r) {
		return false
	}
	cmd, _ := folderDialog(context.Background(), "")
	return cmd != nil
}

// pickFolder answers POST /folders/pick with the folder the person chose in
// the system dialog: {path}, or {cancelled: true}.
func (s *Server) pickFolder(w http.ResponseWriter, r *http.Request) {
	if !s.localRequest(r) {
		writeErr(w, 403, "the folder dialog opens only for the computer Kite runs on")
		return
	}
	start := strings.TrimSpace(r.URL.Query().Get("start"))
	if start != "" {
		if _, _, err := s.inRoot(start); err != nil {
			start = ""
		}
	}
	if start == "" {
		if roots := s.workspaceRoots(); len(roots) > 0 {
			start = roots[0]
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	cmd, clean := folderDialog(ctx, start)
	if cmd == nil {
		writeErr(w, 501, "this system has no folder dialog Kite can open; browse the folders instead")
		return
	}
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && runtime.GOOS != "windows" {
			// osascript, zenity and kdialog exit non-zero when cancelled
			writeJSON(w, 200, map[string]any{"cancelled": true})
			return
		}
		writeErr(w, 500, "the folder dialog failed to open")
		return
	}
	path := clean(string(out))
	if path == "" {
		writeJSON(w, 200, map[string]any{"cancelled": true})
		return
	}
	if err := s.checkWorkspace(path); err != nil {
		writeErr(w, 403, "That folder is outside the folders Kite may work in ("+strings.Join(s.workspaceRoots(), ", ")+"). Add its parent under server.workspace_roots in config.yaml.")
		return
	}
	writeJSON(w, 200, map[string]any{"path": path})
}

// findProjects answers GET /folders/projects: project folders found under
// the workspace roots (a few levels deep), most recently changed first, so
// the person can pick one without looking for it.
func (s *Server) findProjects(w http.ResponseWriter, r *http.Request) {
	type found struct {
		folderRow
		Changed time.Time `json:"changed"`
	}
	deadline := time.Now().Add(3 * time.Second)
	out := []found{}
	visited := 0
	for _, root := range s.workspaceRoots() {
		rt, err := os.OpenRoot(root)
		if err != nil {
			continue
		}
		type item struct {
			rel   string
			depth int
		}
		queue := []item{{".", 0}}
		for len(queue) > 0 && visited < 6000 && len(out) < 300 && time.Now().Before(deadline) {
			it := queue[0]
			queue = queue[1:]
			visited++
			if it.rel != "." && isProject(rt, it.rel) {
				changed := time.Time{}
				if st, err := rt.Stat(it.rel); err == nil {
					changed = st.ModTime()
				}
				for _, m := range []string{".git", "package.json", "go.mod", "pyproject.toml"} {
					if st, err := rt.Stat(filepath.Join(it.rel, m)); err == nil && st.ModTime().After(changed) {
						changed = st.ModTime()
					}
				}
				out = append(out, found{folderRow{Name: filepath.Base(it.rel), Path: filepath.Join(root, it.rel), Project: true}, changed.UTC()})
				continue // a project's own folders are not projects of their own
			}
			if it.depth >= 4 {
				continue
			}
			f, err := rt.Open(it.rel)
			if err != nil {
				continue
			}
			entries, _ := f.ReadDir(-1)
			f.Close()
			for _, e := range entries {
				name := e.Name()
				if !e.IsDir() || strings.HasPrefix(name, ".") || skipDirs[strings.ToLower(name)] {
					continue
				}
				low := strings.ToLower(name)
				if it.depth == 0 && (low == "music" || low == "videos" || low == "pictures" || low == "saved games" || low == "contacts" || low == "favorites" || low == "links" || low == "searches" || low == "library" || low == "applications") {
					continue
				}
				queue = append(queue, item{filepath.Join(it.rel, name), it.depth + 1})
			}
		}
		rt.Close()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Changed.After(out[j].Changed) })
	writeJSON(w, 200, map[string]any{"projects": out, "complete": time.Now().Before(deadline) && visited < 6000})
}

// ---------- a new project on the server ----------

var folderNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// newFolder answers POST /folders/new {parent, name, git}: it makes the
// folder name inside parent (a folder within the workspace roots; empty: the
// first root) and, with git, clones that repository into it. On a server
// nobody has a file manager for, this is how a project gets there.
func (s *Server) newFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
		Git    string `json:"git"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"name\": ..., \"git\": ...}")
		return
	}
	req.Git = strings.TrimSpace(req.Git)
	req.Name = strings.TrimSpace(req.Name)
	if req.Git != "" {
		u, err := url.Parse(req.Git)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			writeErr(w, 400, "the repository address must start with https:// and carry no sign-in")
			return
		}
		if req.Name == "" {
			req.Name = strings.TrimSuffix(path.Base(u.Path), ".git")
		}
	}
	if !folderNameRE.MatchString(req.Name) || req.Name == "." || req.Name == ".." {
		writeErr(w, 400, "the name may hold letters, digits, dots, dashes and underscores")
		return
	}
	if roots := s.workspaceRoots(); req.Parent == "" && len(roots) > 0 {
		req.Parent = roots[0]
	}
	if !s.mayUseWorkspace(r, req.Parent) {
		writeErr(w, 403, "that folder is outside the folders Kite may work in")
		return
	}
	// everything below goes through the root that holds the parent, so no
	// name or link can lead outside it
	root, rel, err := s.inRoot(req.Parent)
	if err != nil {
		writeErr(w, 403, err.Error())
		return
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rt.Close()
	relNew := filepath.Join(rel, req.Name)
	if _, err := rt.Lstat(relNew); err == nil {
		writeErr(w, 409, req.Name+" is already there")
		return
	}
	if err := rt.Mkdir(relNew, 0o755); err != nil {
		writeErr(w, 500, "the folder could not be made")
		return
	}
	dir := filepath.Join(root, relNew)
	if req.Git == "" {
		writeJSON(w, 201, map[string]any{"path": dir})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	// the address is data: it follows "--", and nothing the repository names
	// runs while it is fetched. The clone lands in the folder just made.
	cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath="+os.DevNull, "-c", "protocol.file.allow=never", "clone", "--quiet", "--", req.Git, ".")
	cmd.Dir = dir
	cmd.Env = append(sandbox.ScrubEnv(os.Environ()), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true")
	sandbox.NoWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = rt.RemoveAll(relNew)
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		if msg == "" {
			msg = err.Error()
		}
		writeErr(w, 502, "git clone failed: "+msg)
		return
	}
	writeJSON(w, 201, map[string]any{"path": dir})
}
