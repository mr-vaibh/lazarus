package restore

import (
	"strings"
	"testing"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

func leaf(id, uuid string) *model.SplitNode {
	return &model.SplitNode{Session: &model.TermSession{ID: id, PaneUUID: uuid}}
}

func kinds(p *Plan) []string {
	var out []string
	for _, a := range p.Terminal {
		out = append(out, describe(a))
	}
	return out
}

func TestTerminalSplitTree(t *testing.T) {
	// vertical{ A, horizontal{ B, C } }
	root := &model.SplitNode{Vertical: true, Children: []*model.SplitNode{leaf("A", "UA"),
		{Children: []*model.SplitNode{leaf("B", "UB"), leaf("C", "UC")}}}}
	root.Children[1].Children[0].Session.NameOverride = "server"
	root.Children[1].Children[0].Session.Badge = "B"
	s := &model.Snapshot{ID: "S1", Terminal: &model.TerminalState{FocusedWindow: "w1", Windows: []model.Window{{ID: "w1", Frame: model.Rect{X: 1, Y: 2, W: 800, H: 600},
		TitleOverride: "My Window", SelectedTab: 1,
		Tabs: []model.Tab{{ID: "t0", Root: leaf("Z", "UZ"), TitleOverride: "logs"}, {ID: "t1", Root: root, ActiveSession: "C"}}}}}}
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	k := kinds(p)
	want := []string{
		"new window w1 (tab t2, session s3) frame=1,2 800x600: /usr/local/bin/lazarus pane-exec UZ",
		`tab t2 title "logs"`,
		"new tab t4 in w1 (session s5): /usr/local/bin/lazarus pane-exec UA",
		"split s6 right of s5: /usr/local/bin/lazarus pane-exec UB",
		"split s7 below s6: /usr/local/bin/lazarus pane-exec UC",
		"set pane sizes in tab t4",
		"session s6 props {Name:server Badge:B TabColor: Profile: FontSize:0}",
		"focus session s7",
		`window w1 title "My Window"`,
		"select tab t4",
		"focus session s7",
	}
	if strings.Join(k, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(k, "\n"), strings.Join(want, "\n"))
	}
	// layout tree carries plan refs, not saved session ids, and no scrollback
	for _, a := range p.Terminal {
		if a.Kind == TALayout {
			ids := []string{}
			for _, l := range a.Root.Leaves() {
				ids = append(ids, l.ID)
				if l.Scroll != nil {
					t.Error("scroll in layout tree")
				}
			}
			if strings.Join(ids, ",") != "s5,s6,s7" {
				t.Fatalf("layout refs %v", ids)
			}
		}
	}
	if p.Summary.Windows != 1 || p.Summary.Tabs != 2 || p.Summary.Panes != 4 || len(p.Launches) != 4 {
		t.Fatalf("summary %+v", p.Summary)
	}
}

func TestTerminalKeepsLiveTabsByPaneUUID(t *testing.T) {
	s := &model.Snapshot{ID: "S1", Terminal: &model.TerminalState{Windows: []model.Window{
		{ID: "w1", Tabs: []model.Tab{{Root: leaf("A", "UA")}, {Root: leaf("B", "UB")}}},
		{ID: "w2", Tabs: []model.Tab{{Root: leaf("C", "UC")}}},
	}}}
	live := Live{Terminal: &model.TerminalState{Windows: []model.Window{{ID: "LIVE-W", Tabs: []model.Tab{
		{Root: &model.SplitNode{Session: &model.TermSession{ID: "LIVE-S", PaneUUID: "UA"}}},
		{Root: &model.SplitNode{Session: &model.TermSession{ID: "OTHER"}}}, // no uuid: never matches
	}}}}}
	p := BuildPlan(s, live, testOpts(), newWorld())
	k := kinds(p)
	want := []string{
		"keep w1 (still open: LIVE-W) window 1 still open",
		"keep UA (still open: LIVE-S) tab still open",
		"new tab t2 in w1 (session s3): /usr/local/bin/lazarus pane-exec UB",
		"new window w4 (tab t5, session s6) frame=0,0 0x0: /usr/local/bin/lazarus pane-exec UC",
		"select tab t5",
	}
	if strings.Join(k, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(k, "\n"))
	}
	if launchFor(p, "UA") != nil {
		t.Fatal("live tab got a launch (would duplicate)")
	}
}

func TestTerminalTmuxAttachAndCCTabs(t *testing.T) {
	att := &model.SplitNode{Session: &model.TermSession{ID: "A", PaneUUID: "UA", TmuxSocket: sock, TmuxSession: "work"}}
	cc := &model.SplitNode{Session: &model.TermSession{ID: "G", PaneUUID: "UG", TmuxSocket: sock, TmuxSession: "main", TmuxCC: true}}
	s := &model.Snapshot{ID: "S1", Terminal: &model.TerminalState{Windows: []model.Window{
		{Tabs: []model.Tab{{Root: att}, {Root: cc}, {TmuxCC: true, Root: leaf("x", "UX")}}}}}}
	p := BuildPlan(s, Live{}, testOpts(), newWorld())
	a := launchFor(p, "UA")
	if a == nil || a.Program != "tmux -S "+sock+" attach-session -t work" || a.Class != model.ClassAutoRestart {
		t.Fatalf("attach launch %+v", a)
	}
	if g := launchFor(p, "UG"); g == nil || g.Program != "tmux -S "+sock+" -CC attach-session -t main" {
		t.Fatalf("-CC launch %+v", g)
	}
	if launchFor(p, "UX") != nil {
		t.Fatal("tmux -CC integration tab recreated (iTerm2 does that itself)")
	}
	// the same pane uuid appearing twice gets one launch
	s.Terminal.Windows[0].Tabs = append(s.Terminal.Windows[0].Tabs, model.Tab{Root: &model.SplitNode{Session: &model.TermSession{ID: "A2", PaneUUID: "UA", TmuxSession: "work"}}})
	p = BuildPlan(s, Live{}, testOpts(), newWorld())
	n := 0
	for _, l := range p.Launches {
		if l.PaneUUID == "UA" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d launches for UA", n)
	}
}

func TestTerminalBrokenTreesDontPanic(t *testing.T) {
	s := &model.Snapshot{ID: "S1", Terminal: &model.TerminalState{Windows: []model.Window{{Tabs: []model.Tab{
		{Root: nil},
		{Root: &model.SplitNode{Children: []*model.SplitNode{}}},
		{Root: &model.SplitNode{Vertical: true, Children: []*model.SplitNode{leaf("A", ""), {Children: nil}, leaf("B", "UB")}}},
	}}}}}
	p := BuildPlan(s, Live{}, testOpts(), newWorld())
	if !hasLine(p.Warnings, "no sessions saved") {
		t.Fatalf("warnings %v", p.Warnings)
	}
	// session without a uuid gets a derived one
	if launchFor(p, DerivedUUID("S1", "term", "A")) == nil || launchFor(p, "UB") == nil {
		t.Fatalf("launches %+v", p.Launches)
	}
}

// A tab from before install (no shell file; only the folder the terminal reported and a claude
// found in Claude Code's registry) reopens in its folder and resumes its exact session.
func TestTerminalUntrackedTabFolderAndRegistryClaude(t *testing.T) {
	u := "loc-0b1c2d3e-0000-0000-0000-000000000001"
	s := &model.Snapshot{ID: "S1", Terminal: &model.TerminalState{Windows: []model.Window{{ID: "w1",
		Tabs: []model.Tab{{Root: leaf("A", u)}}}}},
		Shells:   map[string]model.ShellState{u: {PaneUUID: u, Cwd: "/w/chat"}},
		Programs: map[string]model.PaneProgram{u: {Kind: model.KindClaude}},
		Panes: map[string]model.PaneRecord{u: {PaneUUID: u, Claude: &model.ClaudeSession{SessionID: "841d8486-f772-4d77-a414-5a8b6ba62d10",
			Cwd: "/w/chat", Args: []string{"claude"}, PermissionMode: "auto", TranscriptPath: "/t/841d.jsonl", Source: "registry"},
			Activity: &model.Activity{State: model.StateIdle}}},
	}
	o := testOpts()
	o.Transcripts = map[string]bool{"841d8486-f772-4d77-a414-5a8b6ba62d10": true}
	p := BuildPlan(s, Live{}, o, newWorld("/w/chat"))
	l := launchFor(p, u)
	if l == nil || !hasLine(l.Script, "cd -- /w/chat") || l.Agent == nil ||
		l.Agent.SessionID != "841d8486-f772-4d77-a414-5a8b6ba62d10" || l.Agent.Cwd != "/w/chat" {
		t.Fatalf("launch %+v", l)
	}
	if !l.Agent.Transcript || l.Agent.Continue || l.Agent.Session == nil || l.Agent.Session.PermissionMode != "auto" {
		t.Fatalf("agent %+v", l.Agent)
	}
}
