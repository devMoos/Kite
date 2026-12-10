package cli

import "testing"

func TestLocalBase(t *testing.T) {
	for addr, want := range map[string]string{
		"":                 "http://127.0.0.1:7878",
		"127.0.0.1:7878":   "http://127.0.0.1:7878",
		":9000":            "http://127.0.0.1:9000",
		"0.0.0.0:7878":     "http://127.0.0.1:7878",
		"[::]:7878":        "http://127.0.0.1:7878",
		"localhost:8080":   "http://127.0.0.1:8080",
		"192.168.1.5:7878": "http://192.168.1.5:7878",
		"garbage":          "http://127.0.0.1:7878",
	} {
		if got := localBase(addr); got != want {
			t.Errorf("localBase(%q) = %q, want %q", addr, got, want)
		}
	}
}
