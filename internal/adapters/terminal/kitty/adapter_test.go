package kitty

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// fakeKitty is a remote-control server speaking kitty's framing on a unix socket.
type fakeKitty struct {
	t    *testing.T
	ln   net.Listener
	path string

	mu     sync.Mutex
	got    []request
	reply  func(r request) (any, error)
	nextID int
}

type rawReq struct {
	Cmd        string          `json:"cmd"`
	Version    []int           `json:"version"`
	NoResponse bool            `json:"no_response"`
	Payload    json.RawMessage `json:"payload"`
}

func newFake(t *testing.T) *fakeKitty {
	dir, err := os.MkdirTemp("", "kt") // short path: unix socket names are limited to ~104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := filepath.Join(dir, "k-1")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeKitty{t: t, ln: ln, path: p, nextID: 100}
	t.Cleanup(func() { _ = ln.Close() })
	go f.serve()
	return f
}

func (f *fakeKitty) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *fakeKitty) handle(c net.Conn) {
	defer c.Close()
	js, err := readFrame(bufio.NewReader(c))
	if err != nil {
		return
	}
	var rr rawReq
	if err := json.Unmarshal(js, &rr); err != nil {
		f.t.Errorf("bad request json %q: %v", js, err)
		return
	}
	var payload map[string]any
	_ = json.Unmarshal(rr.Payload, &payload)
	r := request{Cmd: rr.Cmd, Version: rr.Version, NoResponse: rr.NoResponse, Payload: payload}
	f.mu.Lock()
	f.got = append(f.got, r)
	reply := f.reply
	f.mu.Unlock()
	resp := map[string]any{"ok": true}
	if reply != nil {
		d, err := reply(r)
		if err != nil {
			resp = map[string]any{"ok": false, "error": err.Error()}
		} else if d != nil {
			resp["data"] = d
		}
	}
	b, _ := json.Marshal(resp)
	_, _ = c.Write([]byte(reqPrefix + string(b) + reqSuffix))
}

func (f *fakeKitty) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.got...)
}

func lsFixture(t *testing.T) string {
	b, err := os.ReadFile("testdata/ls.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEncodeFraming(t *testing.T) {
	b, err := Encode("ls", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasPrefix(s, "\x1bP@kitty-cmd{") || !strings.HasSuffix(s, "}\x1b\\") {
		t.Fatalf("bad frame %q", s)
	}
	var r rawReq
	if err := json.Unmarshal(b[len(reqPrefix):len(b)-2], &r); err != nil {
		t.Fatal(err)
	}
	if r.Cmd != "ls" || len(r.Version) != 3 || r.NoResponse {
		t.Fatalf("bad request %+v", r)
	}
}

func TestBuildTreeSplitsPairs(t *testing.T) {
	oss, err := ParseLS([]byte(lsFixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{TTYOf: func(pid int) string { return fmt.Sprintf("/dev/pts/%d", pid-1000) }})
	st := a.toModel(oss)
	if len(st.Windows) != 2 || st.FocusedWindow != "1" {
		t.Fatalf("windows %+v", st)
	}
	t1 := st.Windows[0].Tabs[0]
	// pairs: V[1, H[2, 3]]; overlay window 5 folded into group 2
	r := t1.Root
	if !r.Vertical || len(r.Children) != 2 || r.Children[0].Session.ID != "1" ||
		r.Children[1].Vertical || len(r.Children[1].Children) != 2 ||
		r.Children[1].Children[0].Session.ID != "2" || r.Children[1].Children[1].Session.ID != "3" {
		b, _ := json.Marshal(r)
		t.Fatalf("bad tree %s", b)
	}
	if t1.Layout != "splits" || t1.TitleOverride != "" || t1.ActiveSession != "1" {
		t.Fatalf("tab1 %+v", t1)
	}
	ls := r.Leaves()
	if ls[0].PaneUUID != "uuid-env" || ls[1].PaneUUID != "uuid-cmd" || ls[2].PaneUUID != "uuid-var" {
		t.Fatalf("pane uuids %q %q %q", ls[0].PaneUUID, ls[1].PaneUUID, ls[2].PaneUUID)
	}
	if ls[0].TTY != "/dev/pts/1" || ls[0].Cwd != "/home/u/src" || ls[0].Cols != 100 || ls[0].Rows != 50 {
		t.Fatalf("leaf0 %+v", ls[0])
	}
	t2 := st.Windows[0].Tabs[1]
	if t2.TitleOverride != "build" || !t2.Root.Vertical || t2.Root.Children[1].Vertical || len(t2.Root.Children[1].Children) != 2 {
		b, _ := json.Marshal(t2)
		t.Fatalf("tall tab %s", b)
	}
	if st.Windows[1].Tabs[0].Root.Session == nil || st.Windows[1].Tabs[0].Root.Session.ID != "8" {
		t.Fatalf("single window tab")
	}
}

func TestSnapshotOverSocket(t *testing.T) {
	f := newFake(t)
	fix := lsFixture(t)
	f.reply = func(r request) (any, error) {
		if r.Cmd == "ls" {
			return fix, nil // kitty sends ls data as a JSON string
		}
		return nil, fmt.Errorf("unexpected %s", r.Cmd)
	}
	a := New(Options{Addr: "unix:" + f.path})
	ctx := context.Background()
	if !a.Available(ctx) {
		t.Fatal("not available")
	}
	st, err := a.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.App != "kitty" || len(st.Windows) != 2 || len(st.Windows[0].Tabs) != 2 {
		t.Fatalf("snapshot %+v", st)
	}
}

func TestErrorReply(t *testing.T) {
	f := newFake(t)
	f.reply = func(request) (any, error) { return nil, fmt.Errorf("Remote control is disabled") }
	a := New(Options{Addr: "unix:" + f.path})
	if _, err := a.Snapshot(context.Background()); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("err %v", err)
	}
}

func TestDiscoverFallback(t *testing.T) {
	f := newFake(t)
	f.reply = func(request) (any, error) { return "[]", nil }
	a := New(Options{Addr: "unix:/nonexistent/sock", Discover: func() []string { return []string{"unix:" + f.path} }})
	if _, err := a.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Addr(context.Background()); got != "unix:"+f.path {
		t.Fatalf("addr %q", got)
	}
}

func TestCandidatesFromConfig(t *testing.T) {
	dir, _ := os.MkdirTemp("", "kc")
	defer os.RemoveAll(dir)
	conf := filepath.Join(dir, "kitty.conf")
	_ = os.WriteFile(conf, []byte("# c\nallow_remote_control yes\ninclude extra.conf\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "extra.conf"), []byte("listen_on unix:"+dir+"/mykitty\n"), 0o600)
	lo := ListenOnFromConfig(conf)
	if lo != "unix:"+dir+"/mykitty" {
		t.Fatalf("listen_on %q", lo)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "mykitty-4242"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_ = os.WriteFile(filepath.Join(dir, "mykitty-9999"), nil, 0o600) // not a socket
	c := Candidates(lo)
	if len(c) != 1 || c[0] != "unix:"+dir+"/mykitty-4242" {
		t.Fatalf("candidates %v", c)
	}
	if WatchPath(lo) != dir {
		t.Fatalf("watch %q", WatchPath(lo))
	}
	if c := Candidates("unix:" + dir + "/k-{kitty_pid}.sock"); len(c) != 0 {
		t.Fatalf("placeholder %v", c)
	}
}

func TestApplyPlan(t *testing.T) {
	f := newFake(t)
	var mu sync.Mutex
	win2tab := map[int]int{}
	nextTab := 10
	f.reply = func(r request) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		p, _ := r.Payload.(map[string]any)
		switch r.Cmd {
		case "launch":
			f.nextID++
			id := f.nextID
			switch p["type"] {
			case "os-window", "tab":
				nextTab++
				win2tab[id] = nextTab
			default:
				win2tab[id] = 11
			}
			return fmt.Sprint(id), nil
		case "ls":
			if p["match_tab"] != nil {
				return `[{"id":7,"tabs":[{"id":11,"windows":[{"id":101,"columns":80,"lines":24},{"id":102,"columns":80,"lines":24}]}]}]`, nil
			}
			m, _ := p["match"].(string)
			var wid int
			fmt.Sscanf(m, "id:%d", &wid)
			tab := win2tab[wid]
			if tab == 0 {
				tab = 11
			}
			return fmt.Sprintf(`[{"id":7,"tabs":[{"id":%d,"windows":[{"id":%d,"columns":80,"lines":24}]}]}]`, tab, wid), nil
		}
		return nil, nil
	}
	a := New(Options{Addr: "unix:" + f.path})
	cmd := func(u string) []string { return []string{"/bin/lazarus", "pane-exec", u} }
	root := &model.SplitNode{Vertical: true, Children: []*model.SplitNode{
		{Session: &model.TermSession{ID: "s1", Cols: 60, Rows: 24}}, {Session: &model.TermSession{ID: "s2", Cols: 40, Rows: 24}}}}
	acts := []restore.TerminalAction{
		{Kind: restore.TAWindow, Ref: "w1", Tab: "t1", Session: "s1", Command: cmd("u1")},
		{Kind: restore.TASplit, Of: "s1", Session: "s2", Vertical: true, Command: cmd("u2")},
		{Kind: restore.TALayout, Tab: "t1", Root: root},
		{Kind: restore.TATab, Ref: "t2", Window: "w1", Session: "s3", Command: cmd("u3")},
		{Kind: restore.TATabTitle, Tab: "t2", Title: "logs"},
		{Kind: restore.TAWindowTitle, Window: "w1", Title: "x"},
		{Kind: restore.TASelectTab, Tab: "t1"},
		{Kind: restore.TAFocus, Session: "s2"},
	}
	ids, err := a.ApplyRefs(context.Background(), acts)
	if err != nil {
		t.Fatal(err)
	}
	if ids["s1"] != "101" || ids["s2"] != "102" || ids["t1"] != "11" || ids["w1"] != "7" || ids["s3"] != "103" || ids["t2"] != "12" {
		t.Fatalf("ids %v", ids)
	}
	var trace []string
	for _, r := range f.requests() {
		p, _ := r.Payload.(map[string]any)
		switch r.Cmd {
		case "launch":
			trace = append(trace, fmt.Sprintf("launch %v %v %v %v %v", p["type"], p["location"], p["next_to"], p["match"], p["var"]))
		case "ls":
			continue
		default:
			b, _ := json.Marshal(p)
			trace = append(trace, r.Cmd+" "+string(b))
		}
	}
	want := []string{
		"launch os-window <nil> <nil> <nil> [lazarus_pane=u1]",
		`goto-layout {"layout":"splits","match":"id:11"}`,
		"launch window vsplit id:101 id:11 [lazarus_pane=u2]",
		`resize-window {"axis":"horizontal","increment":-20,"match":"id:101"}`,
		"launch tab <nil> <nil> id:11 [lazarus_pane=u3]",
		`set-tab-title {"match":"id:12","title":"logs"}`,
		`focus-tab {"match":"id:11"}`,
		`focus-window {"match":"id:102"}`,
	}
	if strings.Join(trace, "\n") != strings.Join(want, "\n") {
		t.Fatalf("trace:\n%s\nwant:\n%s", strings.Join(trace, "\n"), strings.Join(want, "\n"))
	}
}

func TestTextCommands(t *testing.T) {
	f := newFake(t)
	f.reply = func(r request) (any, error) {
		p, _ := r.Payload.(map[string]any)
		if r.Cmd == "get-text" {
			if p["extent"] == "all" {
				return "a\nb\nc\nd\n\n\n", nil
			}
			return "screen", nil
		}
		return nil, nil
	}
	a := New(Options{Addr: "unix:" + f.path})
	ctx := context.Background()
	if err := a.SendText(ctx, "5", "echo hi\n"); err != nil {
		t.Fatal(err)
	}
	s, err := a.Lines(ctx, "5", 2)
	if err != nil || s != "c\nd" {
		t.Fatalf("lines %q %v", s, err)
	}
	sig1, err := a.LineCount(ctx, "5")
	if err != nil || !strings.HasPrefix(sig1, "screen:") {
		t.Fatalf("sig %q %v", sig1, err)
	}
	r := f.requests()[0]
	p := r.Payload.(map[string]any)
	if r.Cmd != "send-text" || p["match"] != "id:5" || p["data"] != "base64:"+base64.StdEncoding.EncodeToString([]byte("echo hi\n")) {
		t.Fatalf("send-text %+v", r)
	}
}

func TestSubscribeDetectsExit(t *testing.T) {
	dir, _ := os.MkdirTemp("", "ks")
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	conns := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
		}
	}()
	a := New(Options{Addr: "unix:" + p})
	var events []string
	var mu sync.Mutex
	done := make(chan error, 1)
	go func() {
		done <- a.Subscribe(context.Background(), func(e ports.Event) { mu.Lock(); events = append(events, e.Kind); mu.Unlock() })
	}()
	// probe conn + idle conn
	var idle net.Conn
	for i := 0; i < 2; i++ {
		idle = <-conns
	}
	time.Sleep(50 * time.Millisecond)
	_ = ln.Close() // kitty quits: socket removed and connections closed
	_ = idle.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Subscribe did not return")
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(events, ",") != "connected,disconnected" {
		t.Fatalf("events %v", events)
	}
}

func TestSubscribeCancel(t *testing.T) {
	f := newFake(t)
	a := New(Options{Addr: "unix:" + f.path})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Subscribe(ctx, func(ports.Event) {}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Subscribe did not return on cancel")
	}
}
