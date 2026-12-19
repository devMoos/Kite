package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/vault"
)

func init() {
	register(command{name: "app", summary: "open Kite as a desktop app (starts the server in the background when it is not running)", usage: "app [--no-window] [--background]", run: cmdApp})
}

// cmdApp is what the Start menu entry, the Store package and a desktop
// shortcut run: make sure `kite serve` answers, make sure there is an API key
// for this computer's app window, and open the dashboard in a window of its
// own (Kite's own window on Windows, Edge or Chrome in app mode elsewhere,
// else the default browser). Started without
// a console on Windows (kitew.exe), it then stays in the notification area.
func cmdApp(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	noWindow := fs.Bool("no-window", false, "only start the server and print the address")
	background := fs.Bool("background", false, "start the server and the tray icon without opening a window (what Windows runs at sign-in)")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	// started by openWindow to be the window: this process shows the page
	// until the window is closed, in a browser's app window if it cannot
	if u := os.Getenv(appWindowEnv); u != "" && ownWindow {
		os.Unsetenv(appWindowEnv)
		if runAppWindow(u) == nil {
			return nil
		}
		return openBrowserWindow(u)
	}
	err := openApp(ctx, app, *noWindow, *background)
	if err != nil {
		showAppError(err.Error())
	}
	return err
}

func openApp(ctx context.Context, app *App, noWindow, background bool) error {
	if remote := strings.TrimRight(strings.TrimSpace(app.Cfg.App.Remote), "/"); remote != "" {
		// a Kite on a server: nothing runs on this computer, and the
		// server asks who is there
		u, err := url.Parse(remote)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost"))) {
			return fmt.Errorf("app.remote in config.yaml must be an https:// address, not %q", remote)
		}
		if noWindow {
			fmt.Fprintln(app.Out, remote)
			return nil
		}
		if background {
			return nil
		}
		return openWindow(remote + "/#app")
	}
	base := localBase(app.Cfg.Server.Addr)
	if !healthy(base) {
		if err := startServer(); err != nil {
			return fmt.Errorf("could not start the Kite server: %w", err)
		}
		deadline := time.Now().Add(20 * time.Second)
		for !healthy(base) {
			if time.Now().After(deadline) {
				return fmt.Errorf("the Kite server did not answer at %s; its log is in %s", base, appDataDir())
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	if noWindow {
		fmt.Fprintln(app.Out, base)
		return nil
	}
	key, err := appKey(ctx, app)
	if err != nil {
		return err
	}
	if !background {
		if err := openWindow(base + "/#app&key=" + url.QueryEscape(key)); err != nil {
			return err
		}
	}
	// from a terminal the command ends here; from the Start menu or at
	// sign-in it keeps an icon in the notification area
	if !trayAvailable || (hasConsole() && !background) {
		return nil
	}
	if err := runTray(ctx, app, base, key); err != nil && !errors.Is(err, errAlreadyRunning) {
		return err
	}
	return nil
}

// localBase turns the server's listen address into a URL on this computer.
func localBase(addr string) string {
	if addr == "" {
		addr = "127.0.0.1:7878"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://127.0.0.1:7878"
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "localhost" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func healthy(base string) bool {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := c.Get(base + "/api/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// appDataDir holds what belongs to this computer only: the server's log and
// the app window's browser profile.
func appDataDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "Kite")
}

// startServer runs `kite serve` detached, with no console window, its output
// going to serve.log.
func startServer() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := appDataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "serve.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "serve")
	// the provider keys were taken out of this process's environment
	cmd.Env = append(os.Environ(), vault.HeldEnv()...)
	cmd.Stdout, cmd.Stderr = log, log
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// the tray's Quit stops this server, and only this one
	_ = os.WriteFile(filepath.Join(dir, "serve.pid"), []byte(fmt.Sprintln(cmd.Process.Pid)), 0o600)
	return cmd.Process.Release()
}

// appKey returns the API key the app window signs in with. It is made once,
// kept in app.key next to the config (readable by this user only), and made
// again when it was revoked.
func appKey(ctx context.Context, app *App) (string, error) {
	path := filepath.Join(app.Dir, "app.key")
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if k, err := app.Store.VerifyAPIKey(ctx, tok); err == nil && k != nil {
			return tok, nil
		}
	}
	host, _ := os.Hostname()
	name := "app"
	if host != "" {
		name = "app-" + strings.ToLower(host)
	}
	_, tok, err := app.Store.CreateAPIKey(ctx, name)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// appWindowEnv carries the address to the process that becomes the window.
// It is not an argument because the address holds this computer's key, and
// arguments are what other programs list.
const appWindowEnv = "KITE_APP_WINDOW"

// openWindow opens u in a window of its own. On Windows that is a window of
// Kite's, without a title bar, held by a second Kite process so that it
// outlives the command; elsewhere, and when that window cannot be made, it
// is a browser's app window.
func openWindow(u string) error {
	if ownWindow {
		if exe, err := os.Executable(); err == nil {
			cmd := exec.Command(exe, "app")
			cmd.Env = append(os.Environ(), appWindowEnv+"="+u)
			detach(cmd)
			if err := cmd.Start(); err == nil {
				return cmd.Process.Release()
			}
		}
	}
	return openBrowserWindow(u)
}

// openBrowserWindow opens u in Edge, Chrome or Chromium in app mode with a
// profile kept for Kite, or in the default browser when none is there.
func openBrowserWindow(u string) error {
	if b := findAppBrowser(); b != "" {
		profile := filepath.Join(appDataDir(), "window")
		cmd := exec.Command(b, "--app="+u, "--user-data-dir="+profile, "--no-first-run", "--no-default-browser-check",
			"--disable-extensions", "--disable-sync", "--window-size=1320,880")
		detach(cmd)
		if err := cmd.Start(); err == nil {
			return cmd.Process.Release()
		}
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if err := cmd.Start(); err != nil {
		return errors.New("no browser to open Kite in; open " + strings.SplitN(u, "#", 2)[0] + " yourself")
	}
	return cmd.Process.Release()
}

func findAppBrowser() string {
	var paths []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
			if d := os.Getenv(env); d != "" {
				paths = append(paths,
					filepath.Join(d, `Microsoft\Edge\Application\msedge.exe`),
					filepath.Join(d, `Google\Chrome\Application\chrome.exe`))
			}
		}
	case "darwin":
		paths = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	default:
		for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
			if p, err := exec.LookPath(n); err == nil {
				paths = append(paths, p)
			}
		}
	}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
