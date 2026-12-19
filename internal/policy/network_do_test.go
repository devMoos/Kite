package policy

import (
	"context"
	"net"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/sandbox"
)

// A name on the allow list that resolves to this machine or its network is
// refused; one with the network on is asked about.
func TestAllowedNameResolvingToALocalAddressIsRefused(t *testing.T) {
	old := LookupIP
	t.Cleanup(func() { LookupIP = old })
	LookupIP = func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "evil.example":
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		case "meta.example":
			return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("169.254.169.254")}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	ws, err := sandbox.NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default().Policy
	cfg.Network = true
	cfg.NetworkAllow = []string{"evil.example", "meta.example", "good.example", "localhost"}
	listed, err := New("workspace-write", cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(e *Engine, u string) Decision { return e.Evaluate(Action{Kind: KindNetwork, URL: u}).Decision }
	for u, want := range map[string]Decision{
		"https://evil.example/":  Deny,
		"https://meta.example/":  Deny,
		"https://good.example/":  Allow,
		"http://localhost:3000/": Allow, // the list names a local target itself
	} {
		if d := fetch(listed, u); d != want {
			t.Errorf("%s: %s, want %s", u, d, want)
		}
	}
	cfg.NetworkAllow = nil
	open, err := New("workspace-write", cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	if d := fetch(open, "https://evil.example/"); d != Ask {
		t.Errorf("a public name that resolves to 127.0.0.1 with the network on: %s", d)
	}
	if !LocalIP(net.ParseIP("100.100.100.200")) || LocalIP(net.ParseIP("93.184.216.34")) {
		t.Error("LocalIP")
	}
}
