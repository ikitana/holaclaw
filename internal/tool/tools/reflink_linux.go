package tools

import (
	"os"

	"golang.org/x/sys/unix"
)

// reflink makes dst share src's blocks, copy-on-write (FICLONE). It fails,
// with dst untouched, on a filesystem that cannot or across two of them.
func reflink(dst, src *os.File) error {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
}
