package tools

import (
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile makes dst share src's data where the filesystem can (btrfs, XFS).
func cloneFile(dst, src *os.File) bool {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) == nil
}
