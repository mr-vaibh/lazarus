// Package fs implements Lazarus's on-disk storage: crash-safe atomic writes,
// advisory file locks, the snapshot ring buffer and the content-addressed scroll store.
package fs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// DirPerm and FilePerm are the permissions of every directory and file Lazarus creates (§14).
const (
	DirPerm  = 0o700
	FilePerm = 0o600
)

var tmpSeq atomic.Uint64

// WriteAtomic writes data to path so that a crash at any moment leaves either the old
// or the new content: temp file → fsync → rename → fsync directory.
func WriteAtomic(path string, data []byte) error {
	return writeAtomic(path, data, true)
}

// WriteAtomicNoSync is WriteAtomic without fsync. Used only for high-frequency, low-value
// files (dirty flags) where losing the last write is harmless; rename is still atomic.
func WriteAtomicNoSync(path string, data []byte) error {
	return writeAtomic(path, data, false)
}

func writeAtomic(path string, data []byte, sync bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp."+strconv.Itoa(os.Getpid())+"."+strconv.FormatUint(tmpSeq.Add(1), 10))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FilePerm)
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	_, werr := f.Write(data)
	if werr == nil && sync {
		werr = syncFile(f)
	}
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, werr)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", path, err)
	}
	if sync {
		return SyncDir(dir)
	}
	return nil
}

// SyncDir fsyncs a directory so a rename inside it is durable.
func SyncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- our own state directory
	if err != nil {
		return fmt.Errorf("open dir: %w", err)
	}
	defer d.Close()
	if err := syncFile(d); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EBADF) {
		return fmt.Errorf("sync dir: %w", err)
	}
	return nil
}

// Lock is an advisory flock held on an open file.
type Lock struct{ f *os.File }

// LockFile takes an exclusive flock on path, waiting up to timeout.
// A zero timeout tries once (non-blocking).
func LockFile(path string, timeout time.Duration) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), DirPerm); err != nil {
		return nil, fmt.Errorf("mkdir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, FilePerm) // #nosec G304 -- lock path inside state dir
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	deadline := time.Now().Add(timeout)
	delay := time.Millisecond
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return &Lock{f: f}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || !time.Now().Before(deadline) {
			_ = f.Close()
			if errors.Is(err, unix.EWOULDBLOCK) {
				return nil, ErrLocked
			}
			return nil, fmt.Errorf("flock %s: %w", path, err)
		}
		time.Sleep(delay)
		if delay < 20*time.Millisecond {
			delay *= 2
		}
	}
}

// ErrLocked is returned when a lock is held by someone else.
var ErrLocked = errors.New("locked by another process")

// Unlock releases the lock.
func (l *Lock) Unlock() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	return err
}

// WriteLockOwner records the current pid in an already-held lock file (for status output).
func (l *Lock) WriteLockOwner() {
	if l == nil || l.f == nil {
		return
	}
	_ = l.f.Truncate(0)
	_, _ = l.f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
}

// Touch sets a file's mtime to now, creating it empty if missing (no fsync; used for dirty flags).
func Touch(path string) error {
	now := time.Now()
	if err := os.Chtimes(path, now, now); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), DirPerm); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, FilePerm) // #nosec G304 -- state path
	if err != nil {
		return err
	}
	return f.Close()
}
