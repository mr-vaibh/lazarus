//go:build darwin

package darwin

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Cloner copies files with APFS clonefile (copy-on-write), falling back to a plain copy.
type Cloner struct{}

// Clone copies src to dst.
func (Cloner) Clone(src, dst string) error {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.EEXIST) {
		return err
	}
	return CopyFile(src, dst)
}

// CopyFile is a plain copy with 0600 permissions.
func CopyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- journaled file named by Claude's hook
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}
