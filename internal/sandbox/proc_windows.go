//go:build windows

package sandbox

import (
	"fmt"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// killTree terminates the process and all its children.
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	_ = cmd.Process.Kill()
}

var labelOnce sync.Map // workspace root -> error of labelling it low integrity

// platformIsolate applies Windows isolation.
//
// job: the command is put into a job object that ends every process in it
// when the command ends, so nothing it started lives on unseen.
//
// strict: in addition the command runs with a low-integrity token. Windows
// then refuses its writes to anything not labelled low integrity, which is
// nearly everything a user owns. The workspace is labelled low once so that
// the command can still work in it.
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
		root := e.Workspace.Root
		res, done := labelOnce.Load(root)
		if !done {
			msg := ""
			if lerr := labelLow(root); lerr != nil {
				msg = lerr.Error()
			}
			res, _ = labelOnce.LoadOrStore(root, msg)
		}
		if msg, _ := res.(string); msg != "" {
			lerr := fmt.Errorf("%s", msg)
			windows.CloseHandle(job)
			tok.Close()
			return nil, lerr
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

// labelLow marks the workspace (and what is created in it) as writable by
// low-integrity processes. It changes the directory's integrity label, not
// who may access it.
func labelLow(root string) error {
	out, err := exec.Command("icacls", root, "/setintegritylevel", "(OI)(CI)L").CombinedOutput()
	if err != nil {
		return fmt.Errorf("label workspace low integrity: %v: %s", err, firstLine(string(out)))
	}
	return nil
}
