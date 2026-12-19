package sandbox

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Landlock is the Linux isolation that needs neither root nor user
// namespaces, so it works where bubblewrap is switched off (Ubuntu 23.10 and
// later restrict unprivileged user namespaces). A process can only restrict
// itself, so Kite starts itself again with landlockArg, the restarted process
// applies the rules and then becomes the command.
//
// Landlock only ever allows: a rule grants rights below a directory and
// nothing takes them away further down. "Everything but ~/.ssh" is therefore
// spelled out as every sibling on the way to ~/.ssh. For the same reason it
// cannot hide one file inside the workspace or make one directory of it
// read-only; those two are left to the checks around the command.

const landlockArg = "__kite_landlock"

type landlockRules struct {
	Write  []string `json:"write"`  // trees a command may change
	Hidden []string `json:"hidden"` // files and trees it may not read
	// Guarded are paths inside a writable tree that stay read-only
	Guarded []string `json:"guarded,omitempty"`
	NoNet   bool     `json:"no_net"` // refuse TCP
}

const (
	llRead = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	// rights that make sense on a file that is not a directory
	llFile = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
)

// landlockABI is the Landlock version the running kernel offers, 0 for none.
func landlockABI() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
}

// llAll are the filesystem rights the given ABI knows.
func llAll(abi int) uint64 {
	all := uint64(llRead | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		all |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		all |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		all |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return all
}

func init() {
	if len(os.Args) >= 4 && os.Args[1] == landlockArg {
		err := landlockChild(os.Args[2], os.Args[3:])
		fmt.Fprintln(os.Stderr, "kite: landlock:", err)
		os.Exit(126)
	}
}

// landlockChild restricts this process and replaces it with the command.
func landlockChild(encoded string, argv []string) error {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	var rules landlockRules
	if err := json.Unmarshal(raw, &rules); err != nil {
		return err
	}
	// the restriction belongs to a thread; the command must start from this one
	runtime.LockOSThread()
	abi := landlockABI()
	if abi == 0 {
		return errors.New("this kernel has no Landlock")
	}
	attr := unix.LandlockRulesetAttr{Handled_access_fs: llAll(abi)}
	size := unsafe.Sizeof(attr.Handled_access_fs)
	if abi >= 4 {
		size = unsafe.Offsetof(attr.Handled_access_net) + unsafe.Sizeof(attr.Handled_access_net)
		if rules.NoNet {
			attr.Handled_access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		}
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if errno != 0 {
		return fmt.Errorf("create ruleset: %w", errno)
	}
	ruleset := int(fd)
	all := llAll(abi)
	allow := func(path string, access uint64) {
		f, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil {
			return
		}
		defer unix.Close(f)
		var st unix.Stat_t
		if unix.Fstat(f, &st) != nil {
			return
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
		case unix.S_IFLNK:
			return // access is decided where the link leads
		default:
			access &= llFile
		}
		rule := unix.LandlockPathBeneathAttr{Allowed_access: access & all, Parent_fd: int32(f)}
		unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
	}
	hidden := map[string]bool{}
	for _, h := range rules.Hidden {
		hidden[filepath.Clean(h)] = true
	}
	// onTheWay: a hidden place lies at or below dir
	onTheWay := func(dir string) bool {
		for h := range hidden {
			if dir == "/" || under(h, dir) {
				return true
			}
		}
		return false
	}
	var grant func(path string, access uint64)
	grant = func(path string, access uint64) {
		if hidden[path] {
			return
		}
		if !onTheWay(path) {
			allow(path, access)
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return
		}
		for _, e := range entries {
			grant(filepath.Join(path, e.Name()), access)
		}
	}
	grant("/", llRead)
	// write access goes around guarded paths the same way: a directory with
	// one inside it is not allowed as a whole, its other entries are. Nothing
	// new can then be created in that directory.
	guarded := map[string]bool{}
	for _, g := range rules.Guarded {
		guarded[filepath.Clean(g)] = true
	}
	guardInside := func(dir string) bool {
		for g := range guarded {
			if under(g, dir) {
				return true
			}
		}
		return false
	}
	var grantWrite func(path string)
	grantWrite = func(path string) {
		if hidden[path] || guarded[path] {
			return
		}
		if !onTheWay(path) && !guardInside(path) {
			allow(path, all)
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return
		}
		for _, e := range entries {
			grantWrite(filepath.Join(path, e.Name()))
		}
	}
	for _, w := range rules.Write {
		grantWrite(filepath.Clean(w))
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0); errno != 0 {
		return fmt.Errorf("restrict: %w", errno)
	}
	unix.Close(ruleset)
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	return syscall.Exec(bin, argv, os.Environ())
}

// landlockProbe checks that a command can be started under Landlock here.
func landlockProbe() error {
	if landlockABI() == 0 {
		return errors.New("this kernel has no Landlock (it needs Linux 5.13 or later with the landlock security module on)")
	}
	argv, err := landlockArgv(landlockRules{Write: []string{os.TempDir()}}, []string{"true"})
	if err != nil {
		return err
	}
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("Landlock cannot start a command (%s)", firstLine(string(out)))
	}
	return nil
}

func landlockArgv(rules landlockRules, argv []string) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find Kite's own program: %w", err)
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}
	return append([]string{self, landlockArg, base64.RawURLEncoding.EncodeToString(raw)}, argv...), nil
}

// landlockWrap turns argv into a command that runs under Landlock.
func (e *Executor) landlockWrap(argv []string) ([]string, error) {
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	rules := landlockRules{NoNet: !e.AllowNetwork}
	for _, w := range append(append(e.landlockWorkspace(), "/tmp", "/var/tmp", "/dev", os.TempDir()), e.writable()...) {
		rules.Write = append(rules.Write, real(w))
	}
	if e.GuardReadOnly {
		// Landlock only adds rights going down a tree, so a path that must
		// stay read-only cannot lie below one that is writable: the child
		// allows the entries around a guarded path one by one
		root := real(e.Workspace.Root)
		for _, p := range e.ReadOnly {
			if rel, err := filepath.Rel(e.Workspace.Root, p); err == nil && e.Workspace.Contains(p) && rel != "." {
				rules.Guarded = append(rules.Guarded, filepath.Join(root, rel))
			}
		}
	}
	dirs, files := e.hidden()
	for _, h := range append(dirs, files...) {
		// Inside a workspace the command may write, Landlock cannot take one
		// file away without also stopping new files beside it (rights only
		// add up going down a tree); there a protected file stays readable
		// and its values are hidden from output. A workspace the command only
		// reads (an app without "write") has nothing to create: its
		// protected files are not readable at all.
		if h = real(h); !e.Workspace.Contains(h) || e.WorkspaceReadOnly {
			rules.Hidden = append(rules.Hidden, h)
		}
	}
	return landlockArgv(rules, argv)
}

// landlockWorkspace is what of the workspace a command may write.
func (e *Executor) landlockWorkspace() []string {
	if e.WorkspaceReadOnly {
		return nil
	}
	return []string{e.Workspace.Root}
}

// landlockDetail describes what Landlock does on this kernel.
func landlockDetail() string {
	net := "TCP is refused while the network is off (UDP, and so DNS, is not restricted: Landlock has no rule for it)"
	if landlockABI() < 4 {
		net = "the network is not restricted on this kernel (that needs Linux 6.7)"
	}
	return "Landlock: commands write only inside the workspace, temp and build caches; ~/.ssh, cloud credentials and Kite's own data cannot be read; " + net +
		"; protected files inside a workspace the command may write stay readable and their values are hidden from output instead (an app that only reads the workspace cannot read them)"
}

// restrictsNetwork reports whether the mode can keep commands off the network here.
func restrictsNetwork(mode string) bool { return mode != IsolationLandlock || landlockABI() >= 4 }
