package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/snapshot"
	"github.com/mr-vaibh/lazarus/internal/platform/fake"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

func testApp(t *testing.T, boot string) (*App, *fake.Fakes) {
	t.Helper()
	dir := t.TempDir()
	l := fs.Layout{ConfigDir: dir, StateDir: dir}
	b, f := fake.NewBundle(boot, time.Now().Add(-time.Hour))
	cfg := policy.Defaults()
	cfg.AutoContinueGraceS = 0
	a := NewWith(l, cfg, b, "/usr/local/bin/lazarus")
	a.Tmux.Sockets = []string{filepath.Join(dir, "no-such-tmux.sock")}
	a.TermOverride = func() (ports.Terminal, ports.ScrollReader, string) { return f.Terminal, nil, "" }
	a.Out, a.Err = os.Stderr, os.Stderr
	a.SleepDelay = 50 * time.Millisecond
	f.Terminal.State = model.TerminalState{App: "fake", Windows: []model.Window{{ID: "w1", Tabs: []model.Tab{{ID: "t1",
		TitleOverride: "my tab", Root: &model.SplitNode{Session: &model.TermSession{ID: "s1", TTY: "/dev/ttys900"}}}}}}}
	return a, f
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func runDaemon(t *testing.T, a *App) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Daemon(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return cancel
}

func TestDaemonSnapshotsAndLayer0(t *testing.T) {
	a, f := testApp(t, "boot-1")
	f.Terminal.SetUp(true)
	runDaemon(t, a)
	waitFor(t, "first snapshot", func() bool { return fs.ReadPointer(a.L.LatestFile()) != "" })
	s, err := a.Store().Load(fs.ReadPointer(a.L.LatestFile()))
	if err != nil {
		t.Fatal(err)
	}
	if s.Terminal == nil || s.Terminal.Windows[0].Tabs[0].TitleOverride != "my tab" || !s.TerminalRunning {
		t.Fatalf("terminal not captured: %+v", s.Terminal)
	}
	// Battery at the Layer 0 threshold: final snapshot, notification, then sleep.
	f.Power.Emit(ports.PowerEvent{Kind: ports.PowerChanged, Status: policy.PowerStatus{Percent: 3, HasBattery: true}})
	waitFor(t, "sleep", func() bool { return sleeps(f) == 1 })
	found := false
	for _, n := range f.Notify.All() {
		if strings.Contains(n, "battery almost empty") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no low-battery notification: %v", f.Notify.All())
	}
}

func sleeps(f *fake.Fakes) int { return f.Power.SleepCount() }

func TestDaemonHoldCancelsLayer0Sleep(t *testing.T) {
	a, f := testApp(t, "boot-1")
	a.SleepDelay = 300 * time.Millisecond
	f.Terminal.SetUp(true)
	runDaemon(t, a)
	waitFor(t, "first snapshot", func() bool { return fs.ReadPointer(a.L.LatestFile()) != "" })
	f.Power.Emit(ports.PowerEvent{Kind: ports.PowerChanged, Status: policy.PowerStatus{Percent: 2, HasBattery: true}})
	time.Sleep(100 * time.Millisecond)
	if err := a.writeHold(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := sleeps(f); n != 0 {
		t.Fatalf("slept %d times despite hold", n)
	}
}

func TestDaemonRestoresPendingWhenTerminalAppears(t *testing.T) {
	// A snapshot from the previous boot with one window.
	old, f0 := testApp(t, "boot-OLD")
	f0.Terminal.Up = true
	col := NewCollector(old)
	col.Term = f0.Terminal
	col.TermUp = func() bool { return true }
	if _, err := col.SaveNow(context.Background(), snapshot.Dirty{Full: true}); err != nil {
		t.Fatal(err)
	}
	pendingID := fs.ReadPointer(old.L.LatestFile())

	// New boot, same state dir.
	b, f := fake.NewBundle("boot-NEW", time.Now())
	a := NewWith(old.L, old.Cfg, b, old.Bin)
	a.Tmux.Sockets = old.Tmux.Sockets
	a.TermOverride = func() (ports.Terminal, ports.ScrollReader, string) { return f.Terminal, nil, "" }
	if got := a.UpdatePendingPointer(); got != pendingID {
		t.Fatalf("pending = %q, want %q", got, pendingID)
	}
	f.Terminal.SetUp(true)
	runDaemon(t, a)
	waitFor(t, "restore applied", func() bool {
		m, err := a.Store().ReadManifest(pendingID)
		return err == nil && m.RestoredInBoot != nil
	})
	applied := f.Terminal.Actions()
	if len(applied) == 0 {
		t.Fatal("no terminal actions applied")
	}
	if fs.ReadPointer(a.L.PendingFile()) != "" {
		t.Fatal("pending pointer not cleared after restore")
	}
	var sawTitle bool
	for _, act := range applied {
		if act.Title == "my tab" {
			sawTitle = true
		}
	}
	if !sawTitle {
		t.Fatalf("hand-set tab title not restored: %+v", applied)
	}
}
