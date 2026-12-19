package cli

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// The app window on Windows: a window of Kite's own with no title bar, and
// the dashboard in it through WebView2, the browser engine that ships with
// Windows 11 and with Edge. A script this window puts in the page
// (window.js) draws the three window buttons and says "drag", "min", "max"
// and "close" to this window.
//
// A browser's app mode cannot do this: its window always has the browser's
// bar on top. When WebView2 is not there or does not start, the caller
// falls back to that.
//
// Everything here runs on one OS thread, the one that made the window:
// WebView2 calls back on it from the message loop.

//go:embed window.js
var windowScript string

var (
	ole32  = syscall.NewLazyDLL("ole32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")
	dwmapi = syscall.NewLazyDLL("dwmapi.dll")

	coInitializeEx        = ole32.NewProc("CoInitializeEx")
	coTaskMemFree         = ole32.NewProc("CoTaskMemFree")
	createSolidBrush      = gdi32.NewProc("CreateSolidBrush")
	dwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
	showWindow            = user32.NewProc("ShowWindow")
	findWindow            = user32.NewProc("FindWindowW")
	isIconic              = user32.NewProc("IsIconic")
	getAsyncKeyState      = user32.NewProc("GetAsyncKeyState")
	systemParametersInfo  = user32.NewProc("SystemParametersInfoW")
	getClientRect         = user32.NewProc("GetClientRect")
	setWindowPos          = user32.NewProc("SetWindowPos")
	releaseCapture        = user32.NewProc("ReleaseCapture")
	sendMessage           = user32.NewProc("SendMessageW")
	isZoomed              = user32.NewProc("IsZoomed")
	getSystemMetrics      = user32.NewProc("GetSystemMetrics")
	loadCursor            = user32.NewProc("LoadCursorW")
	getDpiForSystem       = user32.NewProc("GetDpiForSystem")
	setDpiAwarenessCtx    = user32.NewProc("SetProcessDpiAwarenessContext")
)

const (
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmSetFocus      = 0x0007
	wmGetMinMaxInfo = 0x0024
	wmNCCalcSize    = 0x0083
	wmNCLButtonDown = 0x00A1
	wmDpiChanged    = 0x02E0
	wmWebViewFailed = 0x8000 + 20 // WM_APP+20: WebView2 could not start
	wmStartDrag     = 0x8000 + 21 // WM_APP+21: the page asked to be moved

	wsOverlappedWindow = 0x00CF0000
	swShow, swMinimize = 5, 6
	swMaximize         = 3
	swRestore          = 9
	htCaption          = 2

	hkeyLocalMachine = uintptr(0x80000002)
	keyRead32        = 0x20019 | 0x0200 // KEY_READ | KEY_WOW64_32KEY

	eNoInterface = 0x80004002
)

type winRect struct{ Left, Top, Right, Bottom int32 }

// appWindow is the one window of this process.
var appWindow struct {
	hwnd       uintptr
	url        string
	dataDir    string
	controller uintptr // ICoreWebView2Controller
	webview    uintptr // ICoreWebView2
	ready      bool    // the page is on screen: from here on a failure is not a reason to fall back
	failed     error

	envDone, ctlDone, msgRecv, navStart *comHandler
}

// comHandler is a COM object with one method after IUnknown's three: the
// callbacks WebView2 takes. The table is all there is to it.
type comHandler struct{ vtbl *[4]uintptr }

// word reads the pointer-sized value at address p.
func word(p uintptr) uintptr { return **(**uintptr)(unsafe.Pointer(&p)) }

// at turns an address handed over by Windows into a pointer.
func at(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// comCall calls method number slot of the COM object obj.
func comCall(obj uintptr, slot uintptr, args ...uintptr) uintptr {
	fn := word(word(obj) + slot*unsafe.Sizeof(obj))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

func failedHR(hr uintptr) bool { return int32(uint32(hr)) < 0 }

// handlerQI answers for IUnknown and for the callback interface itself, and
// refuses the interfaces COM asks any object about (marshalling and the
// like, all in the 0000-C000-000000000046 family, and IAgileObject): saying
// yes to one of those would have COM call methods this object does not have.
func handlerQI(this, riid, out uintptr) uintptr {
	id := (*[16]byte)(at(riid))
	std := [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}
	unknown := *id == [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xC0, 0, 0, 0, 0, 0, 0, 0x46}
	agile := *id == [16]byte{0x94, 0x2B, 0xEA, 0x94, 0xCC, 0xE9, 0xE0, 0x49, 0xC0, 0xFF, 0xEE, 0x64, 0xCA, 0x8F, 0x5B, 0x90}
	family := [8]byte(id[8:16]) == std
	if (family && !unknown) || agile {
		*(*uintptr)(at(out)) = 0
		return eNoInterface
	}
	*(*uintptr)(at(out)) = this
	return 0
}

// The handlers live as long as the process: nothing counts them.
func handlerRef(this uintptr) uintptr { return 1 }

func newHandler(invoke any) *comHandler {
	return &comHandler{vtbl: &[4]uintptr{syscall.NewCallback(handlerQI), syscall.NewCallback(handlerRef), syscall.NewCallback(handlerRef), syscall.NewCallback(invoke)}}
}

func (h *comHandler) ptr() uintptr { return uintptr(unsafe.Pointer(h)) }

// webViewDLL finds the WebView2 runtime that is installed: the folder is in
// the registry under Edge's updater, for the machine or for the user.
func webViewDLL() (string, error) {
	const key = `Software\Microsoft\EdgeUpdate\ClientState\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "x86"}[runtime.GOARCH]
	for _, root := range []uintptr{hkeyLocalMachine, hkeyCurrentUser} {
		dir := regString(root, key, "EBWebView")
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, "EBWebView", arch, "EmbeddedBrowserWebView.dll")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("the WebView2 runtime is not installed")
}

func regString(root uintptr, path, name string) string {
	p, _ := syscall.UTF16PtrFromString(path)
	n, _ := syscall.UTF16PtrFromString(name)
	var h syscall.Handle
	if r, _, _ := regOpenKeyEx.Call(root, uintptr(unsafe.Pointer(p)), 0, keyRead32, uintptr(unsafe.Pointer(&h))); r != 0 {
		return ""
	}
	defer regCloseKey.Call(uintptr(h))
	var buf [1024]uint16
	size := uint32(len(buf) * 2)
	var typ uint32
	if r, _, _ := regQueryValueEx.Call(uintptr(h), uintptr(unsafe.Pointer(n)), 0, uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size))); r != 0 || typ != 1 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

// runAppWindow opens u in a frameless window and returns when the window is
// closed. An error means the window never showed the page, and the caller
// can open it another way.
func runAppWindow(u string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dll, err := webViewDLL()
	if err != nil {
		return err
	}
	create, err := syscall.LoadDLL(dll)
	if err != nil {
		return err
	}
	createEnv, err := create.FindProc("CreateWebViewEnvironmentWithOptionsInternal")
	if err != nil {
		return err
	}
	// what the page draws must not be scaled up by Windows afterwards
	if setDpiAwarenessCtx.Find() == nil {
		setDpiAwarenessCtx.Call(^uintptr(3)) // per monitor, version 2 (-4)
	}
	coInitializeEx.Call(0, 2) // apartment threaded
	w := &appWindow
	w.url, w.dataDir = u, filepath.Join(appDataDir(), "webview")
	w.envDone, w.ctlDone, w.msgRecv = newHandler(envCompleted), newHandler(controllerCompleted), newHandler(messageReceived)
	w.navStart = newHandler(navigationStarting)

	inst, _, _ := getModuleHandle.Call(0)
	cls, _ := syscall.UTF16PtrFromString("KiteAppWindow")
	// one window: opening Kite again brings the one that is there to the
	// front, unless this one was asked to show a particular task
	if old, _, _ := findWindow.Call(uintptr(unsafe.Pointer(cls)), 0); old != 0 && !strings.Contains(u, "&go=") {
		if min, _, _ := isIconic.Call(old); min != 0 {
			showWindow.Call(old, swRestore)
		}
		setForegroundWindow.Call(old)
		return nil
	}
	arrow, _, _ := loadCursor.Call(0, 32512)
	dark, _, _ := createSolidBrush.Call(0x00141211) // the dashboard's dark surface, until the page paints
	ico := appIconFile()
	wc := wndClassEx{LpfnWndProc: syscall.NewCallback(appWndProc), HInstance: inst, LpszClassName: cls, HCursor: arrow, HbrBackground: dark,
		HIcon: loadIconSize(ico, 32), HIconSm: loadIconSize(ico, 16)}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := registerClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("window class: %w", err)
	}
	scale := uintptr(96)
	if getDpiForSystem.Find() == nil {
		scale, _, _ = getDpiForSystem.Call()
	}
	// as large as the browser's app window was, no larger than the screen
	// without the taskbar, in the middle of it
	width, height := int32(1320*scale/96), int32(880*scale/96)
	x, y := int32(-0x80000000), int32(-0x80000000) // CW_USEDEFAULT
	var work winRect
	if r, _, _ := systemParametersInfo.Call(0x0030, 0, uintptr(unsafe.Pointer(&work)), 0); r != 0 && work.Right > work.Left {
		if w := work.Right - work.Left - 24; width > w {
			width = w
		}
		if h := work.Bottom - work.Top - 24; height > h {
			height = h
		}
		x, y = work.Left+(work.Right-work.Left-width)/2, work.Top+(work.Bottom-work.Top-height)/2
	}
	title, _ := syscall.UTF16PtrFromString("Kite") // the taskbar and Alt+Tab show it; the window itself has no bar to show it in
	hwnd, _, err := createWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)), wsOverlappedWindow,
		uintptr(x), uintptr(y), uintptr(width), uintptr(height), 0, 0, inst, 0)
	if hwnd == 0 {
		return fmt.Errorf("window: %w", err)
	}
	w.hwnd = hwnd
	// dark window frame and rounded corners where Windows has them
	one := uint32(1)
	dwmSetWindowAttribute.Call(hwnd, 20, uintptr(unsafe.Pointer(&one)), 4)
	// the frame is worked out again now that the window procedure removes the bar
	setWindowPos.Call(hwnd, 0, 0, 0, 0, 0, 0x0020|0x0001|0x0002|0x0004|0x0010) // FRAMECHANGED, no size, move, z-order or activation

	dir, _ := syscall.UTF16PtrFromString(w.dataDir)
	if hr, _, _ := createEnv.Call(1, 0, uintptr(unsafe.Pointer(dir)), 0, w.envDone.ptr()); failedHR(hr) {
		destroyWindow.Call(hwnd)
		return fmt.Errorf("WebView2 did not start (0x%08X)", uint32(hr))
	}
	var m winMsg
	for {
		r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	if !w.ready && w.failed != nil {
		return w.failed
	}
	return nil
}

// appIconFile is the icon on disk: Windows loads icons of a size from files.
func appIconFile() string {
	p := filepath.Join(appDataDir(), "kite.ico")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err == nil {
		_ = os.WriteFile(p, trayIcon, 0o600)
	}
	return p
}

func loadIconSize(path string, px uintptr) uintptr {
	ptr, _ := syscall.UTF16PtrFromString(path)
	h, _, _ := loadImage.Call(0, uintptr(unsafe.Pointer(ptr)), 1, px, px, 0x10)
	return h
}

// webViewFailed ends the window before it showed anything.
func webViewFailed(err error) uintptr {
	appWindow.failed = err
	postMessage.Call(appWindow.hwnd, wmWebViewFailed, 0, 0)
	return 0
}

func envCompleted(this, hr, env uintptr) uintptr {
	if failedHR(hr) || env == 0 {
		return webViewFailed(fmt.Errorf("WebView2 environment (0x%08X)", uint32(hr)))
	}
	// ICoreWebView2Environment::CreateCoreWebView2Controller
	if r := comCall(env, 3, appWindow.hwnd, appWindow.ctlDone.ptr()); failedHR(r) {
		return webViewFailed(fmt.Errorf("WebView2 controller (0x%08X)", uint32(r)))
	}
	return 0
}

func controllerCompleted(this, hr, controller uintptr) uintptr {
	if failedHR(hr) || controller == 0 {
		return webViewFailed(fmt.Errorf("WebView2 controller (0x%08X)", uint32(hr)))
	}
	w := &appWindow
	comCall(controller, 1) // AddRef: kept for the life of the window
	w.controller = controller
	// ICoreWebView2Controller::get_CoreWebView2
	if r := comCall(controller, 25, uintptr(unsafe.Pointer(&w.webview))); failedHR(r) || w.webview == 0 {
		return webViewFailed(fmt.Errorf("WebView2 view (0x%08X)", uint32(r)))
	}
	var settings uintptr
	if r := comCall(w.webview, 3, uintptr(unsafe.Pointer(&settings))); !failedHR(r) && settings != 0 {
		comCall(settings, 10, 0) // put_IsStatusBarEnabled(false): no address bubble in a corner
		comCall(settings, 2)     // Release
	}
	var token int64
	comCall(w.webview, 34, w.msgRecv.ptr(), uintptr(unsafe.Pointer(&token))) // add_WebMessageReceived
	comCall(w.webview, 7, w.navStart.ptr(), uintptr(unsafe.Pointer(&token))) // add_NavigationStarting
	if js, err := syscall.UTF16PtrFromString(windowScript); err == nil {
		comCall(w.webview, 27, uintptr(unsafe.Pointer(js)), 0) // AddScriptToExecuteOnDocumentCreated
	}
	fitWebView()
	addr, _ := syscall.UTF16PtrFromString(w.url)
	if r := comCall(w.webview, 5, uintptr(unsafe.Pointer(addr))); failedHR(r) { // Navigate
		return webViewFailed(fmt.Errorf("WebView2 could not open the page (0x%08X)", uint32(r)))
	}
	comCall(controller, 4, 1) // put_IsVisible(true)
	w.ready = true
	// twice: a process started hidden (as the launcher starts this one, to
	// keep a console from flashing) has its first request to show ignored
	showWindow.Call(w.hwnd, swShow)
	showWindow.Call(w.hwnd, swShow)
	setForegroundWindow.Call(w.hwnd)
	comCall(controller, 12, 0) // MoveFocus: keys go to the page
	return 0
}

// messageReceived takes what the window buttons in the page say.
func messageReceived(this, sender, args uintptr) uintptr {
	var text uintptr
	// ICoreWebView2WebMessageReceivedEventArgs::TryGetWebMessageAsString
	if r := comCall(args, 5, uintptr(unsafe.Pointer(&text))); failedHR(r) || text == 0 {
		return 0
	}
	buf := (*[64]uint16)(at(text))
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	msg := syscall.UTF16ToString(buf[:n])
	coTaskMemFree.Call(text)
	hwnd := appWindow.hwnd
	switch strings.TrimPrefix(msg, "kite:") {
	case "drag":
		// not from inside this callback: moving a window is a loop of its
		// own, and WebView2 hears nothing while one of its callbacks runs
		postMessage.Call(hwnd, wmStartDrag, 0, 0)
	case "min":
		showWindow.Call(hwnd, swMinimize)
	case "max":
		if z, _, _ := isZoomed.Call(hwnd); z != 0 {
			showWindow.Call(hwnd, swRestore)
		} else {
			showWindow.Call(hwnd, swMaximize)
		}
	case "close":
		postMessage.Call(hwnd, uintptr(wmClose), 0, 0)
	}
	return 0
}

// navigationStarting keeps the window on the dashboard. Any other page is
// not shown there but in the default browser, which has an address bar.
func navigationStarting(this, sender, args uintptr) uintptr {
	var uri uintptr
	// ICoreWebView2NavigationStartingEventArgs::get_Uri
	if r := comCall(args, 3, uintptr(unsafe.Pointer(&uri))); failedHR(r) || uri == 0 {
		comCall(args, 8, 1) // put_Cancel(TRUE): what cannot be read is not shown
		return 0
	}
	target := wideString(uri)
	coTaskMemFree.Call(uri)
	if sameDashboard(appWindow.url, target) {
		return 0
	}
	comCall(args, 8, 1) // put_Cancel(TRUE)
	if strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://") {
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
		detach(cmd)
		if cmd.Start() == nil {
			_ = cmd.Process.Release()
		}
	}
	return 0
}

// wideString reads a NUL-terminated UTF-16 string of at most 8192 units.
func wideString(p uintptr) string {
	buf := (*[8192]uint16)(at(p))
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return syscall.UTF16ToString(buf[:n])
}

// fitWebView makes the page fill the window.
func fitWebView() {
	w := &appWindow
	if w.controller == 0 {
		return
	}
	var rc winRect
	getClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rc)))
	// put_Bounds takes the rectangle by value: in two registers on arm64,
	// through a pointer on x64
	if runtime.GOARCH == "arm64" {
		words := (*[2]uintptr)(unsafe.Pointer(&rc))
		comCall(w.controller, 6, words[0], words[1])
		return
	}
	comCall(w.controller, 6, uintptr(unsafe.Pointer(&rc)))
}

func appWndProc(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	w := &appWindow
	switch msg {
	case wmNCCalcSize:
		if wparam == 0 {
			break
		}
		// Keep the left, right and bottom borders Windows gives a window
		// (they are what resizes it) and take the title bar away: the
		// client area starts at the top of the window.
		rc := (*winRect)(at(lparam))
		top := rc.Top
		defWindowProc.Call(hwnd, uintptr(msg), wparam, lparam)
		rc.Top = top
		if z, _, _ := isZoomed.Call(hwnd); z != 0 {
			// a maximized window hangs over the screen's edge by its frame
			frame, _, _ := getSystemMetrics.Call(33) // SM_CYSIZEFRAME
			pad, _, _ := getSystemMetrics.Call(92)   // SM_CXPADDEDBORDER
			rc.Top += int32(frame + pad)
		}
		return 0
	case wmSize:
		fitWebView()
		return 0
	case wmMove:
		if w.controller != 0 {
			comCall(w.controller, 23) // NotifyParentWindowPositionChanged
		}
		return 0
	case wmSetFocus:
		if w.controller != 0 {
			comCall(w.controller, 12, 0)
		}
		return 0
	case wmGetMinMaxInfo:
		// MINMAXINFO: the fourth point is the smallest size a drag can make
		min := (*[2]int32)(unsafe.Add(at(lparam), 24))
		min[0], min[1] = 760, 520
		return 0
	case wmDpiChanged:
		rc := (*winRect)(at(lparam))
		setWindowPos.Call(hwnd, 0, uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top), 0x0004|0x0010)
		return 0
	case wmWebViewFailed:
		destroyWindow.Call(hwnd)
		return 0
	case wmStartDrag:
		// the mouse went down in the page; hand it to Windows as if it had
		// gone down on a title bar, which moves and snaps the window
		// only while the button is still down: Windows would otherwise
		// wait for a release that has already happened and take the next click
		button := uintptr(0x01) // VK_LBUTTON
		if swapped, _, _ := getSystemMetrics.Call(23); swapped != 0 {
			button = 0x02
		}
		if down, _, _ := getAsyncKeyState.Call(button); down&0x8000 == 0 {
			return 0
		}
		releaseCapture.Call()
		sendMessage.Call(hwnd, wmNCLButtonDown, htCaption, 0)
		return 0
	case wmClose:
		if w.controller != 0 {
			comCall(w.controller, 24) // Close
			w.controller = 0
		}
		destroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		postQuitMessage.Call(0)
		return 0
	}
	r, _, _ := defWindowProc.Call(hwnd, uintptr(msg), wparam, lparam)
	return r
}
