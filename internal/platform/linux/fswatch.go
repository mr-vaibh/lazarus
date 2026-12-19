//go:build linux

package linux

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// FSWatch watches files and directories with inotify. It never polls: poll(2) blocks with
// no timeout on the inotify fd and an eventfd that is signalled when the context ends.
type FSWatch struct{}

const (
	// events in a watched directory that count as a change
	inChange = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_CLOSE_WRITE | unix.IN_DELETE | unix.IN_ATTRIB | unix.IN_MOVED_FROM
	// the watched directory itself went away
	inSelfGone = unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_IGNORED | unix.IN_UNMOUNT
	inMask     = inChange | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR
)

// iwEntry is one requested path. A directory target is watched itself ("self"); a file,
// socket or missing path is watched through its parent or nearest existing ancestor, and
// events are filtered by the next path component.
type iwEntry struct {
	target  string
	watched string // directory holding the inotify watch
	wd      int
	exists  bool
	ino     uint64
}

func (e *iwEntry) self() bool { return e.watched == e.target }

// next is the child of watched that leads to target.
func (e *iwEntry) next() string {
	n := e.target
	for filepath.Dir(n) != e.watched && filepath.Dir(n) != n {
		n = filepath.Dir(n)
	}
	return filepath.Base(n)
}

func (e *iwEntry) statTarget() {
	var st unix.Stat_t
	if unix.Lstat(e.target, &st) != nil {
		e.exists, e.ino = false, 0
		return
	}
	e.exists, e.ino = true, st.Ino
}

type iwatcher struct {
	fd   int
	byWD map[int][]*iwEntry
}

func (w *iwatcher) add(e *iwEntry, dir string) error {
	wd, err := unix.InotifyAddWatch(w.fd, dir, inMask)
	if err != nil {
		return err
	}
	e.wd, e.watched = wd, dir
	w.byWD[wd] = append(w.byWD[wd], e)
	return nil
}

func (w *iwatcher) remove(e *iwEntry) {
	if e.wd < 0 {
		return
	}
	l := w.byWD[e.wd]
	for i, x := range l {
		if x == e {
			l = append(l[:i], l[i+1:]...)
			break
		}
	}
	if len(l) == 0 {
		delete(w.byWD, e.wd)
		_, _ = unix.InotifyRmWatch(w.fd, uint32(e.wd)) // #nosec G115 -- wd is non-negative
	} else {
		w.byWD[e.wd] = l
	}
	e.wd = -1
}

// arm (re)places e's watch on the deepest existing directory on the way to its target.
func (w *iwatcher) arm(e *iwEntry) error {
	w.remove(e)
	for tries := 0; tries < 64; tries++ {
		e.statTarget()
		var dir string
		if fi, err := os.Lstat(e.target); err == nil && fi.IsDir() {
			dir = e.target
		} else {
			dir = filepath.Dir(e.target)
		}
		var err error
		for {
			if err = w.add(e, dir); err == nil {
				break
			}
			if !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTDIR) && !errors.Is(err, unix.EACCES) {
				return fmt.Errorf("fswatch %s: inotify_add_watch %s: %w", e.target, dir, err)
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				return fmt.Errorf("fswatch %s: no watchable ancestor: %w", e.target, err)
			}
			dir = parent
		}
		if e.self() {
			return nil
		}
		// Did the next component appear between the stat and the watch? Then go deeper.
		child := filepath.Join(e.watched, e.next())
		if child == e.target {
			return nil
		}
		if fi, err := os.Stat(child); err != nil || !fi.IsDir() {
			return nil
		}
		w.remove(e)
	}
	return fmt.Errorf("fswatch %s: path keeps changing", e.target)
}

// Watch calls fn with the requested path whenever that file or directory changes, is
// created, deleted or renamed (for a directory: whenever an entry in it does). Paths that do
// not exist yet are watched through their nearest existing parent and reported when they
// appear. Watch blocks until ctx is cancelled and then returns nil.
func (FSWatch) Watch(ctx context.Context, paths []string, fn func(path string)) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return fmt.Errorf("fswatch: inotify_init1: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	efd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		return fmt.Errorf("fswatch: eventfd: %w", err)
	}
	defer func() { _ = unix.Close(efd) }()

	w := &iwatcher{fd: fd, byWD: map[int][]*iwEntry{}}
	entries := make([]*iwEntry, 0, len(paths))
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return fmt.Errorf("fswatch %s: %w", p, err)
		}
		e := &iwEntry{target: filepath.Clean(abs), wd: -1}
		if err := w.arm(e); err != nil {
			return err
		}
		entries = append(entries, e)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			var one [8]byte
			binary.NativeEndian.PutUint64(one[:], 1)
			_, _ = unix.Write(efd, one[:])
		case <-done:
		}
	}()
	defer func() { close(done); wg.Wait() }()

	buf := make([]byte, 64<<10)
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(efd), Events: unix.POLLIN}} // #nosec G115
	for {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := unix.Poll(pfd, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return fmt.Errorf("fswatch: poll: %w", err)
		}
		if pfd[1].Revents != 0 || ctx.Err() != nil {
			return nil
		}
		n, err := unix.Read(fd, buf)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				continue
			}
			return fmt.Errorf("fswatch: read: %w", err)
		}
		changed := map[*iwEntry]bool{}
		var order []*iwEntry
		mark := func(e *iwEntry) {
			if !changed[e] {
				changed[e] = true
				order = append(order, e)
			}
		}
		rearm := map[*iwEntry]bool{}
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			wd := int(int32(binary.NativeEndian.Uint32(buf[off:]))) // #nosec G115
			mask := binary.NativeEndian.Uint32(buf[off+4:])
			nl := int(binary.NativeEndian.Uint32(buf[off+12:]))
			name := ""
			if nl > 0 && off+unix.SizeofInotifyEvent+nl <= n {
				name = strings.TrimRight(string(buf[off+unix.SizeofInotifyEvent:off+unix.SizeofInotifyEvent+nl]), "\x00")
			}
			off += unix.SizeofInotifyEvent + nl
			if mask&unix.IN_Q_OVERFLOW != 0 {
				for _, e := range entries {
					mark(e)
					rearm[e] = true
				}
				continue
			}
			for _, e := range append([]*iwEntry(nil), w.byWD[wd]...) {
				switch {
				case mask&inSelfGone != 0:
					rearm[e] = true
					if e.self() {
						mark(e)
					}
				case e.self():
					mark(e)
				case name == e.next():
					if filepath.Join(e.watched, name) == e.target {
						mark(e)
						if mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 {
							if fi, err := os.Lstat(e.target); err == nil && fi.IsDir() {
								rearm[e] = true // a directory target appeared: watch it directly
							}
						}
					} else {
						rearm[e] = true // an intermediate directory appeared or vanished
					}
				}
			}
		}
		for e := range rearm {
			wasExists, wasIno, wasSelf := e.exists, e.ino, e.self()
			if err := w.arm(e); err != nil {
				return err
			}
			if e.exists != wasExists || e.ino != wasIno || e.self() != wasSelf {
				mark(e)
			}
		}
		for _, e := range order {
			fn(e.target)
		}
	}
}
