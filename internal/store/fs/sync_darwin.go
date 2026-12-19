//go:build darwin

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

// syncFile orders the file's data before any later metadata change (the rename) using
// F_BARRIERFSYNC. Go's File.Sync uses F_FULLFSYNC on macOS, which flushes the whole drive
// cache and costs 10–30 ms; a barrier is what crash-consistent atomic replace needs.
func syncFile(f *os.File) error {
	if _, err := unix.FcntlInt(f.Fd(), unix.F_BARRIERFSYNC, 0); err == nil {
		return nil
	}
	return unix.Fsync(int(f.Fd()))
}
