//go:build integration

package iterm2

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// TestLiveITerm2 creates ONE new window (running /bin/sleep), splits it, names things, snapshots
// it and closes exactly that window by id. It never touches any other window, tab or session.
//
//	LAZARUS_TEST_ITERM2=1 go test -tags integration -run TestLiveITerm2 -v ./internal/adapters/terminal/iterm2/
//
// With LAZARUS_TEST_ITERM2_RECORD=1 it also rewrites testdata/snapshot.jsonl and snapshot.golden.json.
func TestLiveITerm2(t *testing.T) {
	if os.Getenv("LAZARUS_TEST_ITERM2") != "1" {
		t.Skip("set LAZARUS_TEST_ITERM2=1 to run against the live iTerm2")
	}
	ctx := context.Background()
	a := New(Options{})
	t.Cleanup(func() { _ = a.Close() })
	if !a.Available(ctx) {
		t.Fatal("iTerm2 API socket not available")
	}
	c, err := a.Conn(ctx)
	if err != nil {
		t.Fatalf("connect (library version %q): %v", LibraryVersion, err)
	}
	t.Logf("connected; library version %q accepted; server protocol version %q", LibraryVersion, c.ProtocolVersion)

	// 1. Create our window. Every command carries a per-run nonce, and the cleanup is
	// registered before anything is created: it closes our window by id and also any window
	// that did not exist before the test and whose sessions all carry the nonce (e.g. a create
	// that timed out on our side), then checks nothing of ours is left.
	nonce := fmt.Sprintf("lazarus-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	sh := func(sleep string, extra string) []string {
		return []string{"/bin/sh", "-c", "exec /bin/sleep " + sleep + " # " + extra + nonce}
	}
	pre, err := c.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	existing := map[string]bool{}
	for _, w := range pre.GetWindows() {
		existing[w.GetWindowId()] = true
	}
	var win string
	t.Cleanup(func() { cleanupTestWindows(t, a, win, existing, nonce) })
	ids, err := a.ApplyRefs(ctx, []restore.TerminalAction{{Kind: restore.TAWindow, Ref: "w1", Tab: "t1", Session: "s1",
		Command: sh("600", ""), Frame: &model.Rect{X: 120, Y: 140, W: 1000, H: 640}}})
	win = ids["w1"]
	if err != nil || win == "" || ids["s1"] == "" || ids["t1"] == "" {
		t.Fatalf("create window: ids=%v err=%v", ids, err)
	}
	t.Logf("created window %s tab %s session %s", win, ids["t1"], ids["s1"])
	keep := []restore.TerminalAction{
		{Kind: restore.TAKeep, Ref: "w1", LiveID: win},
		{Kind: restore.TAKeep, Ref: "t1", LiveID: ids["t1"]},
		{Kind: restore.TAKeep, Ref: "s1", LiveID: ids["s1"]},
	}

	// 2. Split: s1 | (s2 / s3). s2's command checks shell quoting (apostrophe, spaces).
	ids2, err := a.ApplyRefs(ctx, append(keep,
		restore.TerminalAction{Kind: restore.TASplit, Of: "s1", Session: "s2", Vertical: true,
			Command: sh("601", "it's quoted ")},
		restore.TerminalAction{Kind: restore.TASplit, Of: "s2", Session: "s3", Vertical: false, Command: sh("602", "")},
	))
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	keep = append(keep, restore.TerminalAction{Kind: restore.TAKeep, Ref: "s2", LiveID: ids2["s2"]},
		restore.TerminalAction{Kind: restore.TAKeep, Ref: "s3", LiveID: ids2["s3"]})
	// The command must be what runs on each new session's tty (iTerm2 fills jobName lazily for
	// background panes, so ask ps).
	for sid, want := range map[string]string{ids["s1"]: "/bin/sleep 600", ids2["s2"]: "/bin/sleep 601", ids2["s3"]: "/bin/sleep 602"} {
		var args string
		for i := 0; i < 30 && !strings.Contains(args, want); i++ {
			time.Sleep(100 * time.Millisecond)
			vv, err := c.Variables(ctx, "session", sid, "tty")
			if err != nil {
				t.Fatalf("variables: %v", err)
			}
			tty, _ := vv["tty"].(string)
			if tty == "" {
				continue
			}
			out, _ := exec.Command("ps", "-o", "args=", "-t", strings.TrimPrefix(tty, "/dev/")).Output()
			args = string(out)
		}
		t.Logf("session %s runs: %q", sid, strings.TrimSpace(args))
		if !strings.Contains(args, want) {
			t.Errorf("session %s should run %q via the custom command", sid, want)
		}
	}
	mine := map[string]bool{win: true, ids["t1"]: true, ids["s1"]: true, ids2["s2"]: true, ids2["s3"]: true}

	// 3. Layout: move 10 columns from s1 to the right column.
	a.onlyWindows = map[string]bool{win: true}
	before, err := a.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	leaves := before.Windows[0].Tabs[0].Root.Leaves()
	if len(leaves) != 3 {
		t.Fatalf("want 3 leaves, got %+v", before.Windows[0].Tabs[0].Root)
	}
	sz := map[string][2]int{}
	for _, l := range leaves {
		sz[l.ID] = [2]int{l.Cols, l.Rows}
	}
	t.Logf("sizes before layout: %v", sz)
	want1 := sz[ids["s1"]][0] - 10
	layoutRoot := &model.SplitNode{Vertical: true, Children: []*model.SplitNode{
		{Session: &model.TermSession{ID: "s1", Cols: want1, Rows: sz[ids["s1"]][1]}},
		{Children: []*model.SplitNode{
			{Session: &model.TermSession{ID: "s2", Cols: sz[ids2["s2"]][0] + 10, Rows: sz[ids2["s2"]][1]}},
			{Session: &model.TermSession{ID: "s3", Cols: sz[ids2["s3"]][0] + 10, Rows: sz[ids2["s3"]][1]}},
		}},
	}}

	// 4. Layout, names, badge, colour, titles.
	_, err = a.ApplyRefs(ctx, append(keep,
		restore.TerminalAction{Kind: restore.TALayout, Tab: "t1", Root: layoutRoot},
		restore.TerminalAction{Kind: restore.TASessionProps, Session: "s2", Props: &restore.SessionProps{
			Name: "lz-named", Badge: "LZB", TabColor: "#ff8000"}},
		restore.TerminalAction{Kind: restore.TATabTitle, Tab: "t1", Title: "LZ test tab"},
		restore.TerminalAction{Kind: restore.TAWindowTitle, Window: "w1", Title: "LZ test window"},
		restore.TerminalAction{Kind: restore.TASelectTab, Tab: "t1"},
	))
	if err != nil {
		t.Errorf("apply props: %v", err)
	}

	// 5. Scrollback: typed text is echoed by the tty.
	if err := a.SendText(ctx, ids["s1"], "hello-lazarus"); err != nil {
		t.Errorf("send text: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	sig, err := a.LineCount(ctx, ids["s1"])
	t.Logf("line count sig %q err %v", sig, err)
	if err != nil || strings.Count(sig, ":") != 2 {
		t.Errorf("LineCount = %q, %v", sig, err)
	}
	lines, err := a.Lines(ctx, ids["s1"], 50)
	if err != nil || !strings.Contains(lines, "hello-lazarus") {
		t.Errorf("Lines = %q, %v", lines, err)
	}

	// 6. Snapshot (recorded).
	var recMu sync.Mutex
	var rec []fixturePair
	c.setRecorder(func(req *pb.ClientOriginatedMessage, resp *pb.ServerOriginatedMessage) {
		recMu.Lock()
		rec = append(rec, fixturePair{Req: proto.Clone(req).(*pb.ClientOriginatedMessage), Resp: proto.Clone(resp).(*pb.ServerOriginatedMessage)})
		recMu.Unlock()
	})
	st, err := a.Snapshot(ctx)
	c.setRecorder(nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	js, _ := json.MarshalIndent(st, "", "  ")
	t.Logf("snapshot:\n%s", js)
	if len(st.Windows) != 1 || len(st.Windows[0].Tabs) != 1 {
		t.Fatalf("want 1 window/1 tab")
	}
	w := st.Windows[0]
	tab := w.Tabs[0]
	if w.ID != win || tab.ID != ids["t1"] {
		t.Errorf("ids: window %s tab %s", w.ID, tab.ID)
	}
	if w.TitleOverride != "LZ test window" || tab.TitleOverride != "LZ test tab" {
		t.Errorf("titles: window %q tab %q", w.TitleOverride, tab.TitleOverride)
	}
	r := tab.Root
	if r == nil || !r.Vertical || len(r.Children) != 2 || r.Children[0].Session == nil || r.Children[1].Vertical || len(r.Children[1].Children) != 2 {
		t.Fatalf("tree shape wrong: %s", js)
	}
	if got := r.Children[0].Session.Cols; got != want1 {
		t.Errorf("layout: s1 cols = %d, want %d", got, want1)
	}
	s2 := r.Children[1].Children[0].Session
	if s2.ID != ids2["s2"] || s2.NameOverride != "lz-named" || s2.Badge != "LZB" || s2.TabColor != "#ff8000" {
		t.Errorf("s2 props: %+v", s2)
	}
	for _, l := range r.Leaves() {
		if l.TTY == "" || l.Cols == 0 || l.Rows == 0 || l.Profile == "" {
			t.Errorf("leaf missing data: %+v", l)
		}
		if l.ID != s2.ID && l.NameOverride != "" {
			t.Errorf("leaf %s has unexpected name override %q", l.ID, l.NameOverride)
		}
	}
	if w.Frame.W < 500 || w.Frame.H < 300 {
		t.Errorf("frame: %+v", w.Frame)
	}

	// 7. Subscribe: a title change produces an event.
	sctx, scancel := context.WithCancel(ctx)
	evs := make(chan ports.Event, 100)
	subDone := make(chan error, 1)
	go func() { subDone <- a.Subscribe(sctx, func(e ports.Event) { evs <- e }) }()
	waitEvent(t, evs, func(e ports.Event) bool { return e.Kind == "connected" })
	if _, err := c.InvokeMethod(ctx, ids["t1"], `iterm2.set_title(title: "LZ test tab 2")`); err != nil {
		t.Errorf("retitle: %v", err)
	}
	waitEvent(t, evs, func(e ports.Event) bool { return e.Kind == "title" })
	scancel()
	if err := <-subDone; err != nil && err != context.Canceled {
		t.Errorf("subscribe: %v", err)
	}

	if os.Getenv("LAZARUS_TEST_ITERM2_RECORD") == "1" {
		writeFixtures(t, rec, mine, win, st)
	}
}

// cleanupTestWindows closes only windows this test created: the one it knows by id, plus any
// window absent before the test whose every session's custom command contains nonce.
func cleanupTestWindows(t *testing.T, a *Adapter, win string, existing map[string]bool, nonce string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := a.Conn(ctx) // redials if the test's connection died
	if err != nil {
		t.Errorf("cleanup: cannot connect, test window %q may be left open: %v", win, err)
		return
	}
	ours := func() []string {
		ls, err := c.ListSessions(ctx)
		if err != nil {
			t.Errorf("cleanup: list sessions: %v", err)
			return nil
		}
		var out []string
		for _, w := range ls.GetWindows() {
			id := w.GetWindowId()
			if existing[id] {
				continue
			}
			if id == win {
				out = append(out, id)
				continue
			}
			all, n := true, 0
			for _, tab := range w.GetTabs() {
				var walk func(*pb.SplitTreeNode)
				walk = func(nd *pb.SplitTreeNode) {
					for _, l := range nd.GetLinks() {
						if s := l.GetSession(); s != nil {
							n++
							p, err := c.GetProfileProperties(ctx, s.GetUniqueIdentifier(), "Command")
							var cmd string
							if err == nil {
								_ = json.Unmarshal(p["Command"], &cmd)
							}
							all = all && strings.Contains(cmd, nonce)
						} else {
							walk(l.GetNode())
						}
					}
				}
				walk(tab.GetRoot())
			}
			if n > 0 && all {
				out = append(out, id)
			}
		}
		return out
	}
	for _, id := range ours() {
		if err := c.CloseWindows(ctx, id); err != nil {
			t.Errorf("cleanup: close test window %s: %v", id, err)
		} else {
			t.Logf("cleanup: closed test window %s", id)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if left := ours(); len(left) > 0 {
		t.Errorf("cleanup: test windows still open: %v", left)
	}
}

func waitEvent(t *testing.T, ch <-chan ports.Event, ok func(ports.Event) bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-ch:
			if ok(e) {
				return
			}
		case <-deadline:
			t.Errorf("timed out waiting for event")
			return
		}
	}
}

// writeFixtures keeps only our own window's data in the recorded responses and scrubs the home dir.
func writeFixtures(t *testing.T, rec []fixturePair, mine map[string]bool, win string, st model.TerminalState) {
	home, _ := os.UserHomeDir()
	for _, p := range rec {
		if ls := p.Resp.GetListSessionsResponse(); ls != nil {
			var keep []*pb.ListSessionsResponse_Window
			for _, w := range ls.GetWindows() {
				if w.GetWindowId() == win {
					keep = append(keep, w)
				}
			}
			ls.Windows, ls.BuriedSessions = keep, nil
		}
		if fr := p.Resp.GetFocusResponse(); fr != nil {
			var keep []*pb.FocusChangedNotification
			for _, n := range fr.GetNotifications() {
				id := n.GetWindow().GetWindowId() + n.GetSelectedTab() + n.GetSession()
				if mine[id] {
					keep = append(keep, n)
				}
			}
			fr.Notifications = keep
		}
	}
	b, err := marshalFixtures(rec)
	if err != nil {
		t.Fatal(err)
	}
	// iTerm2 escapes "/" inside JSON values, and protojson escapes that backslash again.
	escHome := strings.ReplaceAll(home, "/", `\\/`)
	scrub := func(b []byte) []byte {
		s := strings.ReplaceAll(string(b), escHome, `\\/Users\\/tester`)
		return []byte(strings.ReplaceAll(s, home, "/Users/tester"))
	}
	if err := os.WriteFile(filepath.Join("testdata", "snapshot.jsonl"), scrub(b), 0o644); err != nil {
		t.Fatal(err)
	}
	js, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(filepath.Join("testdata", "snapshot.golden.json"), scrub(append(js, '\n')), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d recorded pairs to testdata/", len(rec))
}
