//go:build darwin

package darwin

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type watchRun struct {
	ch     chan string
	cancel context.CancelFunc
	errc   chan error
}

func startWatch(t *testing.T, paths ...string) *watchRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &watchRun{ch: make(chan string, 100), cancel: cancel, errc: make(chan error, 1)}
	go func() { w.errc <- (FSWatch{}).Watch(ctx, paths, func(p string) { w.ch <- p }) }()
	t.Cleanup(w.stop(t))
	time.Sleep(50 * time.Millisecond) // let Watch arm
	return w
}

func (w *watchRun) stop(t *testing.T) func() {
	return func() {
		w.cancel()
		select {
		case err := <-w.errc:
			if err != nil {
				t.Errorf("Watch: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Watch did not return after cancel")
		}
	}
}

func (w *watchRun) expect(t *testing.T, want string) {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case p := <-w.ch:
			if p == want {
				return
			}
		case <-timeout:
			t.Fatalf("no callback for %s", want)
		}
	}
}

func (w *watchRun) drain() {
	for {
		select {
		case <-w.ch:
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

func (w *watchRun) expectNone(t *testing.T) {
	t.Helper()
	select {
	case p := <-w.ch:
		t.Fatalf("unexpected callback for %s", p)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestWatchDirAndFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f.json")
	if err := os.WriteFile(file, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := startWatch(t, dir, file)
	w.expectNone(t)

	// create a new file in the dir
	if err := os.WriteFile(filepath.Join(dir, "new"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect(t, dir)
	w.drain()

	// append to the file
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("more")
	_ = f.Close()
	w.expect(t, file)
	w.drain()

	// atomic replace: tmp + rename over the file; watch must follow the new inode
	for i := 0; i < 3; i++ {
		tmp := filepath.Join(dir, ".tmp")
		if err := os.WriteFile(tmp, []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, file); err != nil {
			t.Fatal(err)
		}
		w.expect(t, file)
		w.drain()
	}
	if err := os.WriteFile(file, []byte("after replace"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect(t, file)
	w.drain()

	// delete, then recreate
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w.expect(t, file)
	w.drain()
	if err := os.WriteFile(file, []byte("back"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect(t, file)
}

func TestWatchMissingPathAppears(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "a", "b", "c.txt")
	w := startWatch(t, target)

	if err := os.MkdirAll(filepath.Join(base, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	// unrelated sibling: must not report the target
	if err := os.WriteFile(filepath.Join(base, "a", "b", "other"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.expectNone(t)
	if err := os.WriteFile(target, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect(t, target)
	w.drain()
	if err := os.WriteFile(target, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect(t, target)
}

func TestWatchDirDeletedAndRecreated(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w := startWatch(t, dir)
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	w.expect(t, dir)
	w.drain()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.expect(t, dir)
	w.drain()
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect(t, dir)
}

// The iTerm2 API socket case: a unix socket that does not exist yet, under a missing dir.
func TestWatchSocketAppears(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "lzw") // short path: sun_path is limited to 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	sock := filepath.Join(base, "private", "socket")
	w := startWatch(t, sock)

	if err := os.Mkdir(filepath.Join(base, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.expectNone(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	w.expect(t, sock)
	w.drain()
	_ = l.Close() // removes the socket file
	w.expect(t, sock)
	w.drain()
	l2, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	w.expect(t, sock)
}

func TestWatchCancelPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- (FSWatch{}).Watch(ctx, []string{t.TempDir()}, func(string) {}) }()
	time.Sleep(20 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Fatalf("cancel took %v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return")
	}
}
