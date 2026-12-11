//go:build !windows

package vault

import (
	"bytes"
	"errors"
	"os/exec"
	"runtime"
	"strings"
)

func init() {
	switch runtime.GOOS {
	case "darwin":
		if p, err := exec.LookPath("security"); err == nil {
			kcBackend = macKeychain{bin: p}
		}
	default:
		if p, err := exec.LookPath("secret-tool"); err == nil {
			kcBackend = secretService{bin: p}
		}
	}
}

// macKeychain is the login keychain, through /usr/bin/security.
type macKeychain struct{ bin string }

func (macKeychain) Name() string { return "macOS Keychain" }

func (m macKeychain) Store(id string, secret []byte) error {
	// the value goes in on standard input ("security -i" reads commands
	// there), not on a command line other processes can see
	cmd := exec.Command(m.bin, "-i")
	cmd.Stdin = strings.NewReader("add-generic-password -U -a kite -s " + id + " -l \"Kite master key\" -w " + hexSecret(secret) + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(strings.TrimSpace(string(out)) + " " + err.Error())
	}
	return nil
}

func (m macKeychain) Load(id string) ([]byte, error) {
	out, err := exec.Command(m.bin, "find-generic-password", "-a", "kite", "-s", id, "-w").Output()
	if err != nil {
		return nil, errors.New("no such item, or the keychain is locked")
	}
	return fromHexSecret(string(out))
}

func (m macKeychain) Delete(id string) error {
	return exec.Command(m.bin, "delete-generic-password", "-a", "kite", "-s", id).Run()
}

// secretService is the freedesktop Secret Service (GNOME Keyring, KWallet),
// through secret-tool.
type secretService struct{ bin string }

func (secretService) Name() string { return "Secret Service keyring" }

func (s secretService) Store(id string, secret []byte) error {
	cmd := exec.Command(s.bin, "store", "--label=Kite master key", "service", "kite", "account", id)
	cmd.Stdin = strings.NewReader(hexSecret(secret))
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(strings.TrimSpace(string(out)) + " " + err.Error())
	}
	return nil
}

func (s secretService) Load(id string) ([]byte, error) {
	out, err := exec.Command(s.bin, "lookup", "service", "kite", "account", id).Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return nil, errors.New("no such item, or the keyring is locked or not running")
	}
	return fromHexSecret(string(out))
}

func (s secretService) Delete(id string) error {
	return exec.Command(s.bin, "clear", "service", "kite", "account", id).Run()
}
