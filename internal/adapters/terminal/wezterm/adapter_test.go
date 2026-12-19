package wezterm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// listJSON is `wezterm cli list --format json` for: window 0 with tab 0 split as
// [ pane0 | [ pane1 / pane2 ] ] and tab 1 with one pane; window 1 with one tab.
const listJSON = `[
 {"window_id":0,"tab_id":0,"pane_id":0,"workspace":"default","size":{"rows":48,"cols":80,"pixel_width":640,"pixel_height":768,"dpi":96},
  "title":"zsh","cwd":"file://host/home/u/src/","cursor_x":0,"cursor_y":3,"cursor_shape":"Default","cursor_visibility":"Visible",
  "left_col":0,"top_row":0,"tab_title":"","window_title":"zsh","is_active":true,"is_zoomed":false,"tty_name":"/dev/pts/3"},
 {"window_id":0,"tab_id":0,"pane_id":1,"workspace":"default","size":{"rows":24,"cols":79},"title":"htop","cwd":"file://host/tmp",
  "left_col":81,"top_row":0,"tab_title":"","is_active":false,"is_zoomed":false,"tty_name":"/dev/pts/4"},
 {"window_id":0,"tab_id":0,"pane_id":2,"workspace":"default","size":{"rows":23,"cols":79},"title":"vim","cwd":"file://host/my%20dir",
  "left_col":81,"top_row":25,"tab_title":"","is_active":false,"is_zoomed":false,"tty_name":"/dev/pts/5"},
 {"window_id":0,"tab_id":1,"pane_id":3,"workspace":"default","size":{"rows":48,"cols":160},"title":"logs","cwd":"file://host/var/log",
  "left_col":0,"top_row":0,"tab_title":"Logs","is_active":true,"is_zoomed":false,"tty_name":"/dev/pts/6"},
 {"window_id":1,"tab_id":2,"pane_id":4,"workspace":"default","size":{"rows":24,"cols":80},"title":"zsh","cwd":"file://host/",
  "left_col":0,"top_row":0,"tab_title":"","is_active":true,"is_zoomed":false,"tty_name":"/dev/pts/7"}
]`

func TestToModel(t *testing.T) {
	var ps []Pane
	if err := json.Unmarshal([]byte(listJSON), &ps); err != nil {
		t.Fatal(err)
	}
	st := ToModel(ps)
	if len(st.Windows) != 2 || len(st.Windows[0].Tabs) != 2 {
		t.Fatalf("shape %+v", st)
	}
	r := st.Windows[0].Tabs[0].Root
	if !r.Vertical || len(r.Children) != 2 || r.Children[0].Session.ID != "0" || r.Children[1].Vertical ||
		len(r.Children[1].Children) != 2 || r.Children[1].Children[1].Session.ID != "2" {
		b, _ := json.Marshal(r)
		t.Fatalf("tree %s", b)
	}
	l := r.Leaves()
	if l[0].Cwd != "/home/u/src" || l[2].Cwd != "/my dir" || l[0].TTY != "/dev/pts/3" || l[0].Cols != 80 {
		t.Fatalf("leaves %+v %+v", l[0], l[2])
	}
	if st.Windows[0].Tabs[1].TitleOverride != "Logs" || st.Windows[0].Tabs[0].TitleOverride != "" || st.Windows[0].Tabs[0].ActiveSession != "0" {
		t.Fatalf("tabs %+v", st.Windows[0].Tabs)
	}
	if st.Windows[1].Tabs[0].Root.Session.Cwd != "/" {
		t.Fatalf("root cwd %q", st.Windows[1].Tabs[0].Root.Session.Cwd)
	}
}

func TestGeometryGrid(t *testing.T) {
	ip := func(i int) *int { return &i }
	// 2x2 grid where rows are cut first (top: a|b, bottom: c|d with a different column split)
	ps := []Pane{
		{PaneID: 1, LeftCol: ip(0), TopRow: ip(0), Size: Size{Rows: 10, Cols: 30}},
		{PaneID: 2, LeftCol: ip(31), TopRow: ip(0), Size: Size{Rows: 10, Cols: 49}},
		{PaneID: 3, LeftCol: ip(0), TopRow: ip(11), Size: Size{Rows: 10, Cols: 50}},
		{PaneID: 4, LeftCol: ip(51), TopRow: ip(11), Size: Size{Rows: 10, Cols: 29}},
	}
	var leaves []*model.SplitNode
	for _, p := range ps {
		leaves = append(leaves, &model.SplitNode{Session: &model.TermSession{ID: fmt.Sprint(p.PaneID)}})
	}
	n := GeometryTree(ps, leaves)
	if n.Vertical || len(n.Children) != 2 || !n.Children[0].Vertical || !n.Children[1].Vertical {
		b, _ := json.Marshal(n)
		t.Fatalf("grid %s", b)
	}
}

type call struct {
	stdin string
	args  []string
}

func TestApplyAndText(t *testing.T) {
	var calls []call
	next := 10
	run := func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		calls = append(calls, call{string(stdin), args})
		if args[0] != "cli" || args[1] != "--no-auto-start" {
			t.Fatalf("args %v", args)
		}
		switch args[2] {
		case "spawn", "split-pane":
			next++
			return []byte(fmt.Sprintf("%d\n", next)), nil
		case "list":
			return []byte(`[{"window_id":5,"tab_id":7,"pane_id":11},{"window_id":5,"tab_id":8,"pane_id":13}]`), nil
		case "get-text":
			return []byte("a\nb\nc\n\n"), nil
		}
		return nil, nil
	}
	a := New(Options{Run: run, SocketDir: t.TempDir()})
	cmd := []string{"/bin/lazarus", "pane-exec", "u"}
	acts := []restore.TerminalAction{
		{Kind: restore.TAWindow, Ref: "w1", Tab: "t1", Session: "s1", Command: cmd},
		{Kind: restore.TASplit, Of: "s1", Session: "s2", Vertical: true, Command: cmd},
		{Kind: restore.TATab, Ref: "t2", Window: "w1", Session: "s3", Command: cmd},
		{Kind: restore.TATabTitle, Tab: "t2", Title: "Logs"},
		{Kind: restore.TASelectTab, Tab: "t1"},
		{Kind: restore.TAFocus, Session: "s2"},
	}
	ids, err := a.ApplyRefs(context.Background(), acts)
	if err != nil {
		t.Fatal(err)
	}
	if ids["w1"] != "5" || ids["t1"] != "7" || ids["s2"] != "12" || ids["t2"] != "8" || ids["s3"] != "13" {
		t.Fatalf("ids %v", ids)
	}
	var got []string
	for _, c := range calls {
		got = append(got, strings.Join(c.args[2:], " "))
	}
	want := []string{
		"spawn --new-window -- /bin/lazarus pane-exec u",
		"list --format json",
		"split-pane --pane-id 11 --right -- /bin/lazarus pane-exec u",
		"spawn --window-id 5 -- /bin/lazarus pane-exec u",
		"list --format json",
		"set-tab-title --tab-id 8 Logs",
		"activate-tab --tab-id 7",
		"activate-pane --pane-id 12",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(got, "\n"))
	}
	calls = nil
	if err := a.SendText(context.Background(), "3", "-rf\n"); err != nil {
		t.Fatal(err)
	}
	if calls[0].stdin != "-rf\n" || strings.Join(calls[0].args[2:], " ") != "send-text --pane-id 3 --no-paste" {
		t.Fatalf("send-text %+v", calls[0])
	}
	s, _ := a.Lines(context.Background(), "3", 2)
	if s != "b\nc" || strings.Join(calls[1].args[2:], " ") != "get-text --pane-id 3 --start-line -2" {
		t.Fatalf("lines %q %v", s, calls[1].args)
	}
	t.Setenv("WEZTERM_UNIX_SOCKET", "")
	calls = nil
	if a.Available(context.Background()) || len(calls) != 0 {
		t.Fatal("available without a GUI socket, or a subprocess was started")
	}
}
