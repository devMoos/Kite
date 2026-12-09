//go:build !linux

package tools

import "os"

// cloneFile shares data between files where the platform can; here it cannot.
func cloneFile(dst, src *os.File) bool { return false }
