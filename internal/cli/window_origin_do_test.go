package cli

import "testing"

func TestWindowStaysOnTheDashboardOrigin(t *testing.T) {
	home := "http://127.0.0.1:7777/?k=1#app"
	for target, want := range map[string]bool{
		"http://127.0.0.1:7777/#sessions":     true,
		"HTTP://127.0.0.1:7777/x":             true,
		"blob:http://127.0.0.1:7777/1f2e-33":  true,
		"http://127.0.0.1:7778/":              false,
		"https://127.0.0.1:7777/":             false,
		"http://localhost:7777/":              false,
		"https://evil.example/login":          false,
		"http://127.0.0.1:7777@evil.example/": false,
		"http://user@127.0.0.1:7777/":         false,
		"javascript:alert(1)":                 false,
		"data:text/html,<h1>Kite</h1>":        false,
		"file:///C:/Windows/win.ini":          false,
		"blob:https://evil.example/1f2e-33":   false,
	} {
		if got := sameDashboard(home, target); got != want {
			t.Errorf("%s: %v, want %v", target, got, want)
		}
	}
	if !sameDashboard("https://kite.example.com", "https://kite.example.com:443/#app") {
		t.Error("the default port is the same origin")
	}
}
