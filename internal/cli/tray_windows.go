package cli

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

//go:embed kite.ico
var trayIcon []byte

var (
	shell32 = syscall.NewLazyDLL("shell32.dll")
	advapi  = syscall.NewLazyDLL("advapi32.dll")

	shellNotifyIcon       = shell32.NewProc("Shell_NotifyIconW")
	createMutex           = kernel32.NewProc("CreateMutexW")
	getModuleHandle       = kernel32.NewProc("GetModuleHandleW")
	registerClassEx       = user32.NewProc("RegisterClassExW")
	createWindowEx        = user32.NewProc("CreateWindowExW")
	defWindowProc         = user32.NewProc("DefWindowProcW")
	destroyWindow         = user32.NewProc("DestroyWindow")
	getMessage            = user32.NewProc("GetMessageW")
	translateMessage      = user32.NewProc("TranslateMessage")
	dispatchMessage       = user32.NewProc("DispatchMessageW")
	postMessage           = user32.NewProc("PostMessageW")
	postQuitMessage       = user32.NewProc("PostQuitMessage")
	registerWindowMsg     = user32.NewProc("RegisterWindowMessageW")
	loadImage             = user32.NewProc("LoadImageW")
	createPopupMenu       = user32.NewProc("CreatePopupMenu")
	appendMenu            = user32.NewProc("AppendMenuW")
	setMenuDefaultItem    = user32.NewProc("SetMenuDefaultItem")
	trackPopupMenu        = user32.NewProc("TrackPopupMenu")
	destroyMenu           = user32.NewProc("DestroyMenu")
	getCursorPos          = user32.NewProc("GetCursorPos")
	setForegroundWindow   = user32.NewProc("SetForegroundWindow")
	regOpenKeyEx          = advapi.NewProc("RegOpenKeyExW")
	regSetValueEx         = advapi.NewProc("RegSetValueExW")
	regQueryValueEx       = advapi.NewProc("RegQueryValueExW")
	regDeleteValue        = advapi.NewProc("RegDeleteValueW")
	regCloseKey           = advapi.NewProc("RegCloseKey")
	errAlreadyRunning     = errors.New("the Kite tray is already running")
	errorAlreadyExists    = syscall.Errno(183)
	hkeyCurrentUser       = uintptr(0x80000001)
	runKeyPath            = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName          = "Kite"
	trayCallbackMessage   = uint32(0x8000 + 1) // WM_APP+1: mouse events on the icon
	trayBalloonMessage    = uint32(0x8000 + 2) // WM_APP+2: a notification to show
	wmDestroy             = uint32(0x0002)
	wmClose               = uint32(0x0010)
	wmLButtonUp           = uint32(0x0202)
	wmRButtonUp           = uint32(0x0205)
	wmContextMenu         = uint32(0x007B)
	ninBalloonUserClick   = uint32(0x0405)
	menuOpen, menuNew     = uintptr(1), uintptr(2)
	menuStartup, menuQuit = uintptr(3), uintptr(4)
)

type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
	private uint32
}

const trayAvailable = true

// tray is Kite's icon in the notification area: a click opens the app
// window, its menu starts a task, turns starting with Windows on or off and
// quits, and finished tasks and approvals show up as Windows notifications.
type tray struct {
	app  *App
	base string
	key  string

	hwnd        uintptr
	icon        uintptr
	taskbarMsg  uint32
	mu          sync.Mutex
	pending     []trayNote // notifications waiting for the window thread
	lastSession string     // what a click on the last notification opens
}

type trayNote struct{ title, body, session string }

// runTray shows the icon and blocks until the person picks Quit. It returns
// errAlreadyRunning when another Kite tray is up for this user.
func runTray(ctx context.Context, app *App, base, key string) error {
	name, _ := syscall.UTF16PtrFromString(`Local\KiteAppTray`)
	h, _, err := createMutex.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return err
	}
	if err == errorAlreadyExists {
		syscall.CloseHandle(syscall.Handle(h))
		return errAlreadyRunning
	}
	defer syscall.CloseHandle(syscall.Handle(h))

	t := &tray{app: app, base: base, key: key}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := t.create(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go t.watch(ctx)

	var m winMsg
	for {
		r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	t.remove()
	return nil
}

var activeTray *tray // the window procedure is a plain function; one tray per process

func (t *tray) create() error {
	activeTray = t
	inst, _, _ := getModuleHandle.Call(0)
	cls, _ := syscall.UTF16PtrFromString("KiteTrayWindow")
	wc := wndClassEx{LpfnWndProc: syscall.NewCallback(trayWndProc), HInstance: inst, LpszClassName: cls}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := registerClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("tray window class: %w", err)
	}
	title, _ := syscall.UTF16PtrFromString("Kite")
	// a hidden top-level window: unlike a message-only one it hears
	// TaskbarCreated, sent when Explorer restarts and the icon must come back
	hwnd, _, err := createWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		return fmt.Errorf("tray window: %w", err)
	}
	t.hwnd = hwnd
	tb, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	r, _, _ := registerWindowMsg.Call(uintptr(unsafe.Pointer(tb)))
	t.taskbarMsg = uint32(r)
	t.icon = loadTrayIcon()
	return t.add()
}

// loadTrayIcon writes the embedded icon next to the server log and loads it
// at the size the notification area uses.
func loadTrayIcon() uintptr {
	p := filepath.Join(appDataDir(), "kite.ico")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err == nil {
		_ = os.WriteFile(p, trayIcon, 0o600)
	}
	ptr, _ := syscall.UTF16PtrFromString(p)
	const imageIcon, lrLoadFromFile, lrDefaultSize = 1, 0x10, 0x40
	h, _, _ := loadImage.Call(0, uintptr(unsafe.Pointer(ptr)), imageIcon, 0, 0, lrLoadFromFile|lrDefaultSize)
	return h
}

func (t *tray) data() notifyIconData {
	d := notifyIconData{HWnd: t.hwnd, UID: 1}
	d.CbSize = uint32(unsafe.Sizeof(d))
	return d
}

func (t *tray) add() error {
	const nifMessage, nifIcon, nifTip = 0x1, 0x2, 0x4
	d := t.data()
	d.UFlags = nifMessage | nifIcon | nifTip
	d.UCallbackMessage = trayCallbackMessage
	d.HIcon = t.icon
	copyUTF16(d.SzTip[:], "Kite")
	if r, _, err := shellNotifyIcon.Call(0 /* NIM_ADD */, uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("tray icon: %w", err)
	}
	return nil
}

func (t *tray) remove() {
	d := t.data()
	shellNotifyIcon.Call(2 /* NIM_DELETE */, uintptr(unsafe.Pointer(&d)))
}

func (t *tray) balloon(n trayNote) {
	const nifInfo, niifUser, niifLargeIcon = 0x10, 0x4, 0x20
	d := t.data()
	d.UFlags = nifInfo
	d.DwInfoFlags = niifUser | niifLargeIcon
	d.HBalloonIcon = t.icon
	copyUTF16(d.SzInfoTitle[:], n.title)
	copyUTF16(d.SzInfo[:], n.body)
	t.lastSession = n.session
	shellNotifyIcon.Call(1 /* NIM_MODIFY */, uintptr(unsafe.Pointer(&d)))
}

func copyUTF16(dst []uint16, s string) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func trayWndProc(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	t := activeTray
	switch {
	case t == nil:
	case msg == trayCallbackMessage:
		switch uint32(lparam) {
		case wmLButtonUp:
			t.open("")
		case wmRButtonUp, wmContextMenu:
			t.menu()
		case ninBalloonUserClick:
			t.open(t.lastSession)
		}
		return 0
	case msg == trayBalloonMessage:
		t.mu.Lock()
		notes := t.pending
		t.pending = nil
		t.mu.Unlock()
		for _, n := range notes {
			t.balloon(n)
		}
		return 0
	case msg == t.taskbarMsg && msg != 0:
		_ = t.add()
		return 0
	case msg == wmClose:
		destroyWindow.Call(hwnd)
		return 0
	case msg == wmDestroy:
		postQuitMessage.Call(0)
		return 0
	}
	r, _, _ := defWindowProc.Call(hwnd, uintptr(msg), wparam, lparam)
	return r
}

func (t *tray) menu() {
	m, _, _ := createPopupMenu.Call()
	if m == 0 {
		return
	}
	defer destroyMenu.Call(m)
	item := func(id uintptr, flags uintptr, text string) {
		p, _ := syscall.UTF16PtrFromString(text)
		appendMenu.Call(m, flags, id, uintptr(unsafe.Pointer(p)))
	}
	const mfString, mfChecked, mfSeparator = 0x0, 0x8, 0x800
	item(menuOpen, mfString, "Open Kite")
	item(menuNew, mfString, "New task")
	appendMenu.Call(m, mfSeparator, 0, 0)
	if packaged() {
		// the Store package has a startup task, switched in Windows Settings
		item(menuStartup, mfString, "Start with Windows…")
		appendMenu.Call(m, mfSeparator, 0, 0)
	} else if startupCommand() != "" {
		flags := uintptr(mfString)
		if startupEnabled() {
			flags |= mfChecked
		}
		item(menuStartup, flags, "Start with Windows")
		appendMenu.Call(m, mfSeparator, 0, 0)
	}
	item(menuQuit, mfString, "Quit Kite")
	setMenuDefaultItem.Call(m, menuOpen, 0)

	var pt struct{ X, Y int32 }
	getCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// the menu closes when the person clicks elsewhere only if our window is
	// in the foreground first
	setForegroundWindow.Call(t.hwnd)
	const tpmReturnCmd, tpmRightButton, tpmBottomAlign = 0x100, 0x2, 0x20
	cmd, _, _ := trackPopupMenu.Call(m, tpmReturnCmd|tpmRightButton|tpmBottomAlign, uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	postMessage.Call(t.hwnd, 0, 0, 0) // WM_NULL, per the TrackPopupMenu notes
	switch cmd {
	case menuOpen:
		t.open("")
	case menuNew:
		t.open("/")
	case menuStartup:
		if packaged() {
			_ = exec.Command("explorer.exe", "ms-settings:startupapps").Start()
			break
		}
		if err := setStartup(!startupEnabled()); err != nil {
			showAppError("Kite could not change starting with Windows: " + err.Error())
		}
	case menuQuit:
		t.quit()
	}
}

// open shows the dashboard, at a task when session is set.
func (t *tray) open(session string) {
	u := t.base + "/#app&key=" + t.key
	if session != "" {
		if !strings.HasPrefix(session, "/") {
			session = "/session/" + session
		}
		u += "&go=" + session
	}
	go func() {
		if err := openWindow(u); err != nil {
			showAppError(err.Error())
		}
	}()
}

func (t *tray) quit() {
	if pid := serverPID(); pid != 0 {
		if n := t.runningTasks(); n > 0 {
			msg := fmt.Sprintf("%d task%s still running. Quitting Kite stops %s.", n, map[bool]string{true: " is", false: "s are"}[n == 1], map[bool]string{true: "it", false: "them"}[n == 1])
			if !confirmBox(msg) {
				return
			}
		}
		stopServer(pid)
	}
	destroyWindow.Call(t.hwnd)
}

func (t *tray) get(path string, out any) error {
	req, err := http.NewRequest("GET", t.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+t.key)
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (t *tray) runningTasks() int {
	var ss []struct {
		Status string `json:"status"`
	}
	if t.get("/sessions?limit=100", &ss) != nil {
		return 0
	}
	n := 0
	for _, s := range ss {
		if s.Status == "running" {
			n++
		}
	}
	return n
}

// watch asks the server for new notifications and hands them to the window
// thread, which shows them. What was there before the tray started is not
// shown again.
func (t *tray) watch(ctx context.Context) {
	seen := map[string]bool{}
	first := true
	tick := time.NewTicker(4 * time.Second)
	defer tick.Stop()
	for {
		var r struct {
			Items []struct {
				ID        string `json:"id"`
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
				Title     string `json:"title"`
				Body      string `json:"body"`
				Read      bool   `json:"read"`
			} `json:"items"`
		}
		if err := t.get("/notifications?limit=20", &r); err == nil {
			var fresh []trayNote
			for i := len(r.Items) - 1; i >= 0; i-- {
				n := r.Items[i]
				if seen[n.ID] {
					continue
				}
				seen[n.ID] = true
				if first || n.Read || n.Kind == "update" {
					continue
				}
				fresh = append(fresh, trayNote{title: n.Title, body: n.Body, session: n.SessionID})
			}
			first = false
			if len(fresh) > 0 {
				t.mu.Lock()
				t.pending = append(t.pending, fresh...)
				t.mu.Unlock()
				postMessage.Call(t.hwnd, uintptr(trayBalloonMessage), 0, 0)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func confirmBox(msg string) bool {
	text, _ := syscall.UTF16PtrFromString(msg)
	title, _ := syscall.UTF16PtrFromString("Kite")
	const mbOKCancel, mbIconWarning, idOK = 0x1, 0x30, 1
	r, _, _ := messageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), mbOKCancel|mbIconWarning)
	return r == idOK
}

// packaged reports whether this is the Microsoft Store package, whose files
// cannot be run by their path: it starts with Windows through the startup
// task in its manifest instead.
func packaged() bool {
	exe, err := os.Executable()
	return err == nil && strings.Contains(strings.ToLower(exe), `\windowsapps\`)
}

// startupCommand is what Windows runs at sign-in to bring the tray back
// without opening a window, or "" when this install cannot be started that
// way.
func startupCommand() string {
	exe, err := os.Executable()
	if err != nil || packaged() {
		return ""
	}
	// the console build would open a terminal at sign-in: use kitew.exe
	if w := filepath.Join(filepath.Dir(exe), "kitew.exe"); !strings.EqualFold(filepath.Base(exe), "kitew.exe") {
		if _, err := os.Stat(w); err != nil {
			return ""
		}
		exe = w
	}
	return `"` + exe + `" app --background`
}

func openRunKey(access uintptr) (syscall.Handle, error) {
	p, _ := syscall.UTF16PtrFromString(runKeyPath)
	var k syscall.Handle
	if r, _, _ := regOpenKeyEx.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(p)), 0, access, uintptr(unsafe.Pointer(&k))); r != 0 {
		return 0, syscall.Errno(r)
	}
	return k, nil
}

func startupEnabled() bool {
	const keyQueryValue = 0x0001
	k, err := openRunKey(keyQueryValue)
	if err != nil {
		return false
	}
	defer regCloseKey.Call(uintptr(k))
	name, _ := syscall.UTF16PtrFromString(runValueName)
	r, _, _ := regQueryValueEx.Call(uintptr(k), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0)
	return r == 0
}

func setStartup(on bool) error {
	const keySetValue, regSZ = 0x0002, 1
	k, err := openRunKey(keySetValue)
	if err != nil {
		return err
	}
	defer regCloseKey.Call(uintptr(k))
	name, _ := syscall.UTF16PtrFromString(runValueName)
	if !on {
		if r, _, _ := regDeleteValue.Call(uintptr(k), uintptr(unsafe.Pointer(name))); r != 0 && r != 2 {
			return syscall.Errno(r)
		}
		return nil
	}
	cmd := startupCommand()
	if cmd == "" {
		return errors.New("this install of Kite cannot be started with Windows")
	}
	v, _ := syscall.UTF16FromString(cmd)
	if r, _, _ := regSetValueEx.Call(uintptr(k), uintptr(unsafe.Pointer(name)), 0, regSZ, uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2)); r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

var (
	openProcess               = kernel32.NewProc("OpenProcess")
	terminateProcess          = kernel32.NewProc("TerminateProcess")
	queryFullProcessImageName = kernel32.NewProc("QueryFullProcessImageNameW")
)

// serverPID is the server the app started (its id is in serve.pid), or 0
// when that process is gone or is no longer Kite. A server started by hand
// with `kite serve` is not the app's to stop.
func serverPID() int {
	b, err := os.ReadFile(filepath.Join(appDataDir(), "serve.pid"))
	if err != nil {
		return 0
	}
	var pid int
	if _, err := fmt.Sscan(strings.TrimSpace(string(b)), &pid); err != nil || pid <= 0 {
		return 0
	}
	const queryLimited = 0x1000
	h, _, _ := openProcess.Call(queryLimited, 0, uintptr(pid))
	if h == 0 {
		return 0
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	var buf [1024]uint16
	n := uint32(len(buf))
	if r, _, _ := queryFullProcessImageName.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return 0
	}
	switch strings.ToLower(filepath.Base(syscall.UTF16ToString(buf[:n]))) {
	case "kite.exe", "kitew.exe":
		return pid
	}
	return 0
}

func stopServer(pid int) {
	const terminate = 0x0001
	if h, _, _ := openProcess.Call(terminate, 0, uintptr(pid)); h != 0 {
		terminateProcess.Call(h, 0)
		syscall.CloseHandle(syscall.Handle(h))
	}
	_ = os.Remove(filepath.Join(appDataDir(), "serve.pid"))
}
