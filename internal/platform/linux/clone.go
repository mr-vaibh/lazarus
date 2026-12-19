//go:build linux

package linux

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Cloner copies files with the FICLONE ioctl (reflink on btrfs/XFS/bcachefs), falling back
// to a plain copy. The destination is created with O_EXCL and mode 0600.
type Cloner struct{}

// Clone copies src to dst. An existing dst is an error (os.ErrExist).
func (Cloner) Clone(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- journaled file named by Claude's hook
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304
	if err != nil {
		return err
	}
	if err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); err == nil { // #nosec G115
		return out.Close()
	}
	// EOPNOTSUPP / EXDEV / EINVAL: no reflink here; copy the bytes.
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}
