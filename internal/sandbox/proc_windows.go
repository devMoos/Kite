//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
}

// createNoWindow starts a console program without a console window. Kite
// started from the Start menu has no console of its own, and Windows would
// otherwise open a new one, on screen, for every command.
const createNoWindow = 0x08000000

// NoWindow keeps cmd from opening a console window. Windows the program
// itself shows, such as a dialog, still appear.
func NoWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}

// killTree terminates the process and all its children.
func killTree(cmd *exec.Cmd) {
	boxStop(cmd)
	if cmd.Process == nil {
		return
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	NoWindow(kill)
	_ = kill.Run()
	_ = cmd.Process.Kill()
}

var labelOnce sync.Map // path -> "" or the error of labelling it

// Windows gives every process and file an integrity level, and refuses a
// process's writes to anything above its own. A command started at low
// integrity can therefore change only what is labelled low: Kite labels the
// workspace and the build caches, and points the command's temp directory at
// the user's LocalLow folder, which Windows keeps at low integrity. A label
// can also refuse reads from below; Kite puts that on the credential places.
// Labels say nothing about who may access a file, and nothing changes for
// programs the user starts normally.
const (
	labelLowTree   = "S:(ML;OICI;NW;;;LW)"
	labelNoReadDir = "S:(ML;OICI;NWNR;;;ME)"
	labelNoRead    = "S:(ML;;NWNR;;;ME)"
)

// labelOf returns a file's integrity label in SDDL form ("" when it has none).
func labelOf(path string) string {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return ""
	}
	return sd.String()
}

func setLabel(path, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	sacl, _, err := sd.SACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl)
}

// ensureLabel puts a label on path once per process, and not at all when the
// path already carries it.
func ensureLabel(path, sddl, mark string) error {
	key := mark + "|" + strings.ToLower(path)
	if res, done := labelOnce.Load(key); done {
		if msg, _ := res.(string); msg != "" {
			return errors.New(msg)
		}
		return nil
	}
	msg := ""
	if !strings.Contains(labelOf(path), mark) {
		if err := setLabel(path, sddl); err != nil {
			msg = fmt.Sprintf("label %s: %v", path, err)
		}
	}
	labelOnce.Store(key, msg)
	if msg != "" {
		return errors.New(msg)
	}
	return nil
}

// ensureLow makes a directory tree writable for low-integrity commands.
func ensureLow(dir string) error { return ensureLabel(dir, labelLowTree, ";;;LW)") }

// strictProbe checks that this process can start commands at low integrity,
// and that the tools commands lean on still start there. The Unix tools that
// come with Git for Windows (MSYS) share a kernel object between all their
// processes; when one of them already runs at a higher level (Kite was
// started from Git Bash, or a Git Bash window is open), a low-integrity one
// is refused that object and dies at start.
func strictProbe() error {
	tok, err := lowIntegrityToken()
	if err != nil {
		return err
	}
	tok.Close()
	if out, err := lowRun("cmd.exe", "/C", "exit 0"); err != nil {
		return fmt.Errorf("a low-integrity process cannot start here: %v %s", err, firstLine(out))
	}
	for _, tool := range []string{"sh.exe", "bash.exe", "printf.exe"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			continue
		}
		if out, err := lowRun(p, "--version"); err != nil && strings.Contains(out, "msys") {
			return fmt.Errorf("the Unix tools of Git for Windows (%s) cannot start at low integrity while another of them runs at a higher level", p)
		}
		break
	}
	return nil
}

// lowRun runs a program at low integrity and returns what it printed.
func lowRun(name string, args ...string) (string, error) {
	tok, err := lowIntegrityToken()
	if err != nil {
		return "", err
	}
	defer tok.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(tok), CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
	if tmp, err := lowTemp(); err == nil {
		cmd.Dir = tmp
		cmd.Env = append(ScrubEnv(os.Environ()), "TEMP="+tmp, "TMP="+tmp)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// lowTemp is the temp directory of low-integrity commands.
func lowTemp() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "AppData", "LocalLow", "Kite", "Temp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, ensureLow(dir)
}

// platformPrepare gets the machine ready for the plan, once per executor.
// Under strict that is labelling what a command must be able to write. When
// that fails and the mode was not asked for by name, commands run in a job
// object only, and the plan says so.
func platformPrepare(e *Executor, plan IsolationPlan, err error) (IsolationPlan, error) {
	if err != nil || plan.Mode != IsolationStrict {
		return plan, err
	}
	perr := ensureLow(e.Workspace.Root)
	if perr == nil {
		_, perr = lowTemp()
	}
	if perr != nil {
		if e.Isolation != IsolationAuto {
			return plan, perr
		}
		return IsolationPlan{Asked: plan.Asked, Mode: IsolationJob, Degraded: true,
			Detail: "files are not restricted (" + perr.Error() + "); every process a command starts is still contained and ends with it"}, nil
	}
	// a cache that cannot be labelled only makes that tool fail to write it
	for _, w := range e.writable() {
		_ = ensureLow(w)
	}
	return plan, nil
}

// platformIsolate applies Windows isolation.
//
// job: the command is put into a job object that ends every process in it
// when the command ends, so nothing it started lives on unseen.
//
// strict: in addition the command runs with a low-integrity token (see
// above), and the credential places are labelled unreadable for it.
func platformIsolate(cmd *exec.Cmd, mode string, e *Executor) (func(*exec.Cmd) error, error) {
	noop := func(*exec.Cmd) error { return nil }
	if mode != IsolationJob && mode != IsolationStrict {
		return noop, nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("configure job object: %w", err)
	}
	if mode == IsolationStrict {
		tok, err := lowIntegrityToken()
		if err != nil {
			windows.CloseHandle(job)
			return nil, err
		}
		dirs, files := e.hidden()
		for _, d := range dirs {
			if !e.Workspace.Contains(d) {
				_ = ensureLabel(d, labelNoReadDir, "NR")
			}
		}
		for _, f := range files {
			if !e.Workspace.Contains(f) {
				_ = ensureLabel(f, labelNoRead, "NR")
			}
		}
		if tmp, err := lowTemp(); err == nil {
			cmd.Env = append(cmd.Env, "TEMP="+tmp, "TMP="+tmp)
		}
		cmd.SysProcAttr.Token = syscall.Token(tok)
	}
	return func(started *exec.Cmd) error {
		// The process is already running when it joins the job. A child it
		// created in that instant is outside the job; everything later is in.
		h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(started.Process.Pid))
		if err != nil {
			windows.CloseHandle(job)
			return fmt.Errorf("open process: %w", err)
		}
		if err := windows.AssignProcessToJobObject(job, h); err != nil {
			windows.CloseHandle(h)
			windows.CloseHandle(job)
			return fmt.Errorf("assign to job object: %w", err)
		}
		go func() {
			// closing the job when the command has ended ends what it left behind
			_, _ = windows.WaitForSingleObject(h, windows.INFINITE)
			windows.CloseHandle(h)
			windows.CloseHandle(job)
		}()
		return nil
	}, nil
}

// lowIntegrityToken is a copy of this process's token at low integrity.
func lowIntegrityToken() (windows.Token, error) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_ASSIGN_PRIMARY, &cur); err != nil {
		return 0, fmt.Errorf("open process token: %w", err)
	}
	defer cur.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(cur, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, fmt.Errorf("duplicate token: %w", err)
	}
	sid, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err != nil {
		dup.Close()
		return 0, fmt.Errorf("low integrity SID: %w", err)
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: sid, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(dup, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size()); err != nil {
		dup.Close()
		return 0, fmt.Errorf("lower token integrity: %w", err)
	}
	return dup, nil
}
