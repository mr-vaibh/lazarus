//go:build linux

package linux

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type recorder struct {
	mu  sync.Mutex
	got map[string]int
	ch  chan string
}

func newRecorder() *recorder { return &recorder{got: map[string]int{}, ch: make(chan string, 256)} }

func (r *recorder) fn(p string) {
	r.mu.Lock()
	r.got[p]++
	r.mu.Unlock()
	r.ch <- p
}

func (r *recorder) wait(t *testing.T, p string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case g := <-r.ch:
			if g == p {
				return
			}
		case <-deadline:
			t.Fatalf("no event for %s", p)
		}
	}
}

func (r *recorder) drain() {
	for {
		select {
		case <-r.ch:
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

func startWatch(t *testing.T, paths ...string) (*recorder, func()) {
	t.Helper()
	r := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- FSWatch{}.Watch(ctx, paths, r.fn) }()
	time.Sleep(100 * time.Millisecond) // let the watches arm
	return r, func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Watch: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Watch did not return after cancel")
		}
	}
}

func TestWatchDirectory(t *testing.T) {
	d := t.TempDir()
	r, stop := startWatch(t, d)
	defer stop()
	f := filepath.Join(d, "a.json")
	_ = os.WriteFile(f, []byte("1"), 0o600)
	r.wait(t, d)
	// atomic replace (rename into place)
	tmp := filepath.Join(d, ".tmp")
	_ = os.WriteFile(tmp, []byte("2"), 0o600)
	r.drain()
	_ = os.Rename(tmp, f)
	r.wait(t, d)
	_ = os.Remove(f)
	r.wait(t, d)
}

func TestWatchMissingNestedPathAndSocket(t *testing.T) {
	d := t.TempDir()
	target := filepath.Join(d, "a", "b", "sock")
	r, stop := startWatch(t, target)
	defer stop()
	_ = os.MkdirAll(filepath.Join(d, "a", "b"), 0o700)
	_ = os.WriteFile(filepath.Join(d, "a", "b", "other"), nil, 0o600) // not our target
	ln, err := net.Listen("unix", target)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(t, target)
	r.mu.Lock()
	if r.got[target] == 0 {
		t.Fatal("socket appearance not reported")
	}
	r.mu.Unlock()
	r.drain()
	_ = ln.Close() // removes the socket file
	_ = os.Remove(target)
	r.wait(t, target)
}

func TestWatchDirDeletedAndRecreated(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "panes")
	_ = os.Mkdir(sub, 0o700)
	r, stop := startWatch(t, sub)
	defer stop()
	_ = os.RemoveAll(sub)
	r.wait(t, sub)
	_ = os.Mkdir(sub, 0o700)
	r.wait(t, sub)
	r.drain()
	_ = os.WriteFile(filepath.Join(sub, "x"), []byte("1"), 0o600) // watched again directly
	r.wait(t, sub)
}

func TestWatchFileWrite(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "f")
	_ = os.WriteFile(f, []byte("1"), 0o600)
	r, stop := startWatch(t, f)
	defer stop()
	_ = os.WriteFile(filepath.Join(d, "unrelated"), nil, 0o600)
	_ = os.WriteFile(f, []byte("2"), 0o600)
	r.wait(t, f)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) != 1 {
		t.Fatalf("unexpected paths reported: %v", r.got)
	}
}

func TestWatchCancelIdle(t *testing.T) {
	_, stop := startWatch(t, t.TempDir())
	start := time.Now()
	stop()
	if time.Since(start) > time.Second {
		t.Fatal("slow cancel")
	}
}
