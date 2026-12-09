//go:build !linux

package sandbox

import "errors"

func landlockProbe() error { return errors.New("Landlock is a Linux mechanism") }

func landlockDetail() string { return "" }

func (e *Executor) landlockWrap(argv []string) ([]string, error) {
	return nil, errors.New("Landlock is a Linux mechanism")
}

func restrictsNetwork(mode string) bool { return true }
