//go:build !windows

package vault

// On Unix the master key file is protected by 0600 permissions in a 0700
// directory, and, when the user turned it on, by a key in the OS keychain.
func protect(key []byte) ([]byte, error)    { return wrapForDisk(key) }
func unprotect(data []byte) ([]byte, error) { return unwrapFromDisk(data) }
