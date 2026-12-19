//go:build integration && darwin

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/core/snapshot"
	"github.com/mr-vaibh/lazarus/internal/platform"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// TestITerm2SnapshotRestoreEndToEnd: create a window (2 tabs, one split, hand-set titles), snapshot only
// that window, close it, restore it from the snapshot through the planner, check, close it.
// Only windows created by this test are touched, always by exact id.
func TestITerm2SnapshotRestoreEndToEnd(t *testing.T) {
	if os.Getenv("LAZARUS_TEST_ITERM2") != "1" {
		t.Skip("set LAZARUS_TEST_ITERM2=1")
	}
	ctx := context.Background()
	dir := t.TempDir()
	fake := filepath.Join(dir, "fakebin")
	_ = os.WriteFile(fake, []byte("#!/bin/sh\nexec /bin/sleep 600 # LZTEST-E2E\n"), 0o700)
	cfg := policy.Defaults()
	a := NewWith(fs.Layout{ConfigDir: dir, StateDir: dir}, cfg, platform.New(), fake)
	a.Tmux.Sockets = []string{filepath.Join(dir, "none.sock")}
	term := iterm2.New(iterm2.Options{})
	a.TermOverride = func() (ports.Terminal, ports.ScrollReader, string) { return term, term, "" }
	if !term.Available(ctx) {
		t.Skip("iTerm2 API not available")
	}
	before, err := term.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	existing := map[string]bool{}
	for _, w := range before.Windows {
		existing[w.ID] = true
	}
	c, err := term.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var created []string
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		after, err := term.Snapshot(cctx)
		if err != nil {
			return
		}
		for _, w := range after.Windows {
			if existing[w.ID] {
				continue
			}
			for _, tb := range w.Tabs {
				if strings.HasPrefix(tb.TitleOverride, "LZTEST") {
					created = append(created, w.ID)
					break
				}
			}
		}
		if len(created) > 0 {
			_ = c.CloseWindows(cctx, created...)
		}
	})
	cmd := []string{fake}
	refs, err := term.ApplyRefs(ctx, []restore.TerminalAction{
		{Kind: restore.TAWindow, Ref: "w1", Tab: "t1", Session: "s1", Command: cmd, Frame: &model.Rect{X: 200, Y: 200, W: 900, H: 600}},
		{Kind: restore.TASplit, Of: "s1", Session: "s2", Vertical: true, Command: cmd},
		{Kind: restore.TATabTitle, Tab: "t1", Title: "LZTEST tab A"},
		{Kind: restore.TATab, Ref: "t2", Window: "w1", Session: "s3", Command: cmd},
		{Kind: restore.TATabTitle, Tab: "t2", Title: "LZTEST tab B"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	wid := refs["w1"]
	if wid == "" {
		t.Fatal("no window id")
	}
	time.Sleep(time.Second)
	t.Setenv("LAZARUS_TERMINAL_WINDOWS", wid)
	col := NewCollector(a)
	col.Term, col.TermScroll, col.TermUp = term, term, func() bool { return true }
	res, err := col.SaveNow(ctx, snapshot.Dirty{Full: true, Scroll: true})
	if err != nil || res.Unchanged {
		t.Fatalf("snapshot: %v %+v", err, res)
	}
	if err := c.CloseWindows(ctx, wid); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	p, err := a.Restore(ctx, RestoreOpts{From: res.Manifest.ID, Only: "terminal", NoPrograms: true, Term: term})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	restore.Print(os.Stderr, p)
	time.Sleep(2 * time.Second)
	after, err := term.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got *model.Window
	for i, w := range after.Windows {
		if !existing[w.ID] && w.ID != wid && len(w.Tabs) > 0 && strings.HasPrefix(w.Tabs[0].TitleOverride, "LZTEST") {
			got = &after.Windows[i]
		}
	}
	if got == nil {
		t.Fatal("restored window not found")
	}
	if len(got.Tabs) != 2 || got.Tabs[0].TitleOverride != "LZTEST tab A" || got.Tabs[1].TitleOverride != "LZTEST tab B" {
		t.Fatalf("tabs: %+v", got.Tabs)
	}
	if n := len(got.Tabs[0].Root.Leaves()); n != 2 || !got.Tabs[0].Root.Vertical {
		t.Fatalf("split not restored: %d leaves, vertical=%v", n, got.Tabs[0].Root.Vertical)
	}
	t.Logf("restored window %s frame %+v", got.ID, got.Frame)
}
