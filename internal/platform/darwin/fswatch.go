//go:build darwin

package darwin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

// FSWatch watches files and directories with kqueue. It never polls: kevent blocks with no
// timeout and is woken by an EVFILT_USER event when the context is cancelled.
type FSWatch struct{}

const (
	// No NOTE_ATTRIB: reading a directory updates its atime, which would wake the daemon on its own reads.
	kqVnodeFlags = unix.NOTE_WRITE | unix.NOTE_EXTEND | unix.NOTE_DELETE | unix.NOTE_RENAME
	kqCancelID   = 0
)

// watchEntry is one requested path and the vnode currently watched for it: the path
// itself, or (when it does not exist or cannot be opened, e.g. a unix socket) an ancestor.
type watchEntry struct {
	target  string
	watched string // path of the open fd
	fd      int
	exists  bool   // target existed at last check
	ino     uint64 // target inode at last check
	dev     int32
}

// statTarget records whether the target exists and its identity.
func (e *watchEntry) statTarget() {
	var st unix.Stat_t
	if err := unix.Lstat(e.target, &st); err != nil {
		e.exists, e.ino, e.dev = false, 0, 0
		return
	}
	e.exists, e.ino, e.dev = true, st.Ino, st.Dev
}

// arm opens the target, or its nearest existing ancestor, and registers it with kq.
func (e *watchEntry) arm(kq int) error {
	prev := ""
	for {
		again, err := e.armOnce(kq)
		// stop when nothing deeper appeared, or when a retry made no progress
		// (e.g. an existing component cannot be opened).
		if err != nil || !again || e.watched == prev {
			return err
		}
		prev = e.watched
		e.close()
	}
}

// armOnce registers one vnode and reports whether a deeper path component appeared while
// it did so (in which case the caller must try again, or that creation would be missed).
func (e *watchEntry) armOnce(kq int) (bool, error) {
	e.statTarget()
	p := e.target
	if e.exists {
		if fd, err := openEvt(p); err == nil {
			return false, e.register(kq, fd, p)
		}
		// exists but cannot be opened (socket, fifo, permission): watch the parent.
		if err := e.openAncestor(kq, filepath.Dir(p)); err != nil {
			return false, err
		}
		return false, nil
	}
	if err := e.openAncestor(kq, filepath.Dir(p)); err != nil {
		return false, err
	}
	// The next component below the watched directory may have been created between the
	// failed open and the registration.
	next := e.target
	for filepath.Dir(next) != e.watched && filepath.Dir(next) != next {
		next = filepath.Dir(next)
	}
	var st unix.Stat_t
	return unix.Lstat(next, &st) == nil, nil
}

// openAncestor watches p or its nearest existing ancestor.
func (e *watchEntry) openAncestor(kq int, p string) error {
	for {
		fd, err := openEvt(p)
		if err == nil {
			return e.register(kq, fd, p)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return fmt.Errorf("fswatch %s: no watchable ancestor: %w", e.target, err)
		}
		p = parent
	}
}

func (e *watchEntry) register(kq, fd int, p string) error {
	ev := unix.Kevent_t{Ident: uint64(fd), Filter: unix.EVFILT_VNODE, Flags: unix.EV_ADD | unix.EV_CLEAR | unix.EV_ENABLE, Fflags: kqVnodeFlags}
	if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("fswatch %s: kevent add: %w", p, err)
	}
	e.fd, e.watched = fd, p
	return nil
}

func (e *watchEntry) close() {
	if e.fd >= 0 {
		_ = unix.Close(e.fd) // closing the fd removes its kevent
		e.fd = -1
	}
}

func openEvt(p string) (int, error) {
	for {
		fd, err := unix.Open(p, unix.O_EVTONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fd, err
	}
}

// Watch calls fn with the requested path whenever that file or directory changes, is
// created, deleted or renamed. Paths that do not exist yet are watched through their nearest
// existing parent and reported when they appear. Watch blocks until ctx is cancelled and
// then returns nil.
func (FSWatch) Watch(ctx context.Context, paths []string, fn func(path string)) error {
	kq, err := unix.Kqueue()
	if err != nil {
		return fmt.Errorf("fswatch: kqueue: %w", err)
	}
	unix.CloseOnExec(kq)

	entries := make([]*watchEntry, 0, len(paths))
	byFD := make(map[int]*watchEntry, len(paths))
	defer func() {
		for _, e := range entries {
			e.close()
		}
	}()
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			_ = unix.Close(kq)
			return fmt.Errorf("fswatch %s: %w", p, err)
		}
		e := &watchEntry{target: abs, fd: -1}
		if err := e.arm(kq); err != nil {
			_ = unix.Close(kq)
			return err
		}
		entries = append(entries, e)
		byFD[e.fd] = e
	}

	user := unix.Kevent_t{Ident: kqCancelID, Filter: unix.EVFILT_USER, Flags: unix.EV_ADD | unix.EV_CLEAR}
	if _, err := unix.Kevent(kq, []unix.Kevent_t{user}, nil, nil); err != nil {
		_ = unix.Close(kq)
		return fmt.Errorf("fswatch: kevent user: %w", err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			trig := unix.Kevent_t{Ident: kqCancelID, Filter: unix.EVFILT_USER, Fflags: unix.NOTE_TRIGGER}
			_, _ = unix.Kevent(kq, []unix.Kevent_t{trig}, nil, nil)
		case <-done:
		}
	}()
	defer func() {
		close(done)
		wg.Wait()
		_ = unix.Close(kq)
	}()

	events := make([]unix.Kevent_t, 32)
	for {
		if ctx.Err() != nil {
			return nil
		}
		n, err := unix.Kevent(kq, nil, events, nil) // blocks; no timeout
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return fmt.Errorf("fswatch: kevent wait: %w", err)
		}
		changed := make(map[*watchEntry]bool)
		var order []*watchEntry
		for _, ev := range events[:n] {
			if ev.Filter == unix.EVFILT_USER {
				return nil
			}
			e := byFD[int(ev.Ident)]
			if e == nil {
				continue
			}
			if changed[e] {
				continue
			}
			report, err := handleEvent(kq, e, ev.Fflags, byFD)
			if err != nil {
				return err
			}
			if report {
				changed[e] = true
				order = append(order, e)
			}
		}
		for _, e := range order {
			fn(e.target)
		}
	}
}

// handleEvent updates e after a vnode event and reports whether its target changed.
func handleEvent(kq int, e *watchEntry, fflags uint32, byFD map[int]*watchEntry) (bool, error) {
	rearm := func() error {
		delete(byFD, e.fd)
		e.close()
		if err := e.arm(kq); err != nil {
			return err
		}
		byFD[e.fd] = e
		return nil
	}
	if e.watched == e.target {
		if fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME) != 0 {
			if err := rearm(); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	// Watching an ancestor: re-arm (moves deeper if a path component appeared) and
	// report only if the target itself appeared, vanished or was replaced.
	wasExists, wasIno, wasDev := e.exists, e.ino, e.dev
	if err := rearm(); err != nil {
		return false, err
	}
	return e.exists != wasExists || e.ino != wasIno || e.dev != wasDev, nil
}
