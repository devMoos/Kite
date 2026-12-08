//go:build !windows

package vault

// On Unix the master key file is protected by 0600 permissions in a 0700 directory.
func protect(key []byte) ([]byte, error)    { return append([]byte(nil), key...), nil }
func unprotect(data []byte) ([]byte, error) { return data, nil }
