//go:build !darwin

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

// syncFile flushes the file's data to disk.
func syncFile(f *os.File) error { return unix.Fdatasync(int(f.Fd())) }
