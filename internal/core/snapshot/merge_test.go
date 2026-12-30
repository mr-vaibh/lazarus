package snapshot

import (
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

var t0 = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

type world struct {
	procs []model.ProcEntry
	argv  map[int][]string
	cwd   map[int]string
	kids  map[int][]model.Process
}

func (w *world) proc(pid, ppid, pgid, tpgid int, tty, comm string, started time.Time, argv ...string) {
	w.procs = append(w.procs, model.ProcEntry{PID: pid, PPID: ppid, PGID: pgid, TPGID: tpgid, TTY: tty, Comm: comm, StartedAt: started})
	if w.argv == nil {
		w.argv, w.cwd = map[int][]string{}, map[int]string{}
	}
	if len(argv) > 0 {
		w.argv[pid] = argv
	}
	w.cwd[pid] = "/cwd/" + comm
}

func (w *world) inputs() Inputs {
	return Inputs{ID: "snap1", BootID: "boot1", Now: t0, Procs: w.procs, TerminalRunning: true,
		Argv:     func(pid int) []string { return w.argv[pid] },
		Cwd:      func(pid int) string { return w.cwd[pid] },
		Children: func(pid int) []model.Process { return w.kids[pid] },
	}
}

func tmuxOne(paneID string, pid int, tty string) []model.MuxState {
	return []model.MuxState{{Socket: "/tmp/tmux-501/default", Sessions: []model.MuxSession{{Name: "main",
		Windows: []model.MuxWindow{{Index: 0, Panes: []model.MuxPane{{ID: paneID, PID: pid, TTY: tty}}}}}}}}
}

func TestMergeShellMatchedByPID(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 100, "ttys001", "-zsh", t0.Add(-time.Hour))
	in := w.inputs()
	in.Mux = tmuxOne("%1", 100, "/dev/ttys001")
	in.ShellFiles = map[string]model.ShellState{"U1": {PID: 100, Cwd: "/w", TTY: "ttys001"}}
	s := Merge(in)
	p := s.Mux[0].Sessions[0].Windows[0].Panes[0]
	if p.PaneUUID != "U1" || s.Programs["U1"].Kind != model.KindShell || s.Shells["U1"].Cwd != "/w" || s.Shells["U1"].PaneUUID != "U1" {
		t.Fatalf("pane %+v programs %+v shells %+v", p, s.Programs, s.Shells)
	}
}

func TestMergeShellMatchedByTTYOutermostWins(t *testing.T) {
	w := &world{}
	w.proc(200, 1, 200, 200, "ttys002", "zsh", t0.Add(-2*time.Hour))
	w.proc(210, 200, 210, 200, "ttys002", "bash", t0.Add(-time.Hour)) // nested shell
	in := w.inputs()
	in.Mux = tmuxOne("%2", 999, "ttys002") // pane pid unknown → tty match
	in.ShellFiles = map[string]model.ShellState{
		"OUTER": {PID: 200}, "INNER": {PID: 210},
		"CLOSED": {PID: 200, Closed: true},
		"DEAD":   {PID: 4242},
	}
	s := Merge(in)
	if got := s.Mux[0].Sessions[0].Windows[0].Panes[0].PaneUUID; got != "OUTER" {
		t.Fatalf("got %q", got)
	}
	if _, ok := s.Shells["DEAD"]; ok {
		t.Fatal("dead shell kept")
	}
}

func TestMergeClaudeAliveOnThisTTY(t *testing.T) {
	w := &world{kids: map[int][]model.Process{}}
	w.proc(100, 1, 100, 300, "ttys001", "zsh", t0.Add(-time.Hour))
	w.proc(300, 100, 300, 300, "ttys001", "claude", t0.Add(-30*time.Minute), "claude", "--model", "opus")
	// claude's children come from the process table: a Bash-tool shell and an MCP server
	w.proc(301, 300, 301, 300, "ttys001", "zsh", t0.Add(-10*time.Minute), "/bin/zsh", "-c", "npm run dev")
	w.proc(302, 300, 302, 300, "ttys001", "node", t0.Add(-10*time.Minute), "node", "mcp-server.js")
	in := w.inputs()
	in.Mux = tmuxOne("%1", 100, "ttys001")
	in.ShellFiles = map[string]model.ShellState{"U1": {PID: 100}}
	in.PaneFiles = map[string]model.PaneRecord{"U1": {PaneUUID: "U1",
		Claude:   &model.ClaudeSession{SessionID: "S1", PID: 300, StartedAt: t0.Add(-30*time.Minute + time.Second)},
		Activity: &model.Activity{State: model.StateWorking}}}
	s := Merge(in)
	if s.Programs["U1"].Kind != model.KindClaude {
		t.Fatalf("program %+v", s.Programs["U1"])
	}
	r := s.Panes["U1"]
	if r.Claude == nil || r.Activity.State != model.StateWorking {
		t.Fatalf("record dropped: %+v", r)
	}
	if len(r.Claude.Children) != 1 || r.Claude.Children[0].PID != 301 || r.Claude.Children[0].Env != nil {
		t.Fatalf("children %+v", r.Claude.Children)
	}
}

func TestMergeClaudePIDReuseGuard(t *testing.T) {
	// The recorded claude pid is alive but started after the session was recorded: a reused pid.
	w := &world{}
	w.proc(100, 1, 100, 100, "ttys001", "zsh", t0.Add(-time.Hour))
	w.proc(300, 1, 300, 0, "", "mdworker", t0.Add(-time.Minute))
	in := w.inputs()
	in.Mux = tmuxOne("%1", 100, "ttys001")
	in.ShellFiles = map[string]model.ShellState{"U1": {PID: 100}}
	in.PaneFiles = map[string]model.PaneRecord{"U1": {Claude: &model.ClaudeSession{SessionID: "S1", PID: 300,
		StartedAt: t0.Add(-5 * time.Hour)}, Activity: &model.Activity{State: model.StateWorking}}}
	s := Merge(in)
	if s.Programs["U1"].Kind != model.KindShell {
		t.Fatalf("program %+v", s.Programs["U1"])
	}
	if r := s.Panes["U1"]; r.Claude != nil || r.Activity != nil {
		t.Fatalf("stale claude kept: %+v", r)
	}
}

func TestMergeClaudeOnOtherTTYFallsBackToForeground(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 500, "ttys001", "zsh", t0.Add(-time.Hour))
	w.proc(500, 100, 500, 500, "ttys001", "npm", t0.Add(-time.Minute), "npm", "run", "dev")
	w.proc(300, 1, 300, 300, "ttys009", "claude", t0.Add(-time.Hour))
	in := w.inputs()
	in.Mux = tmuxOne("%1", 100, "ttys001")
	in.ShellFiles = map[string]model.ShellState{"U1": {PID: 100}}
	in.PaneFiles = map[string]model.PaneRecord{"U1": {Claude: &model.ClaudeSession{SessionID: "S1", PID: 300, StartedAt: t0.Add(-time.Hour)}}}
	s := Merge(in)
	pr := s.Programs["U1"]
	if pr.Kind != model.KindProgram || len(pr.Job) != 1 || pr.Job[0].Argv[2] != "dev" || pr.Job[0].Cwd != "/cwd/npm" {
		t.Fatalf("program %+v", pr)
	}
}

func TestMergeForegroundJobs(t *testing.T) {
	w := &world{}
	// pane 1: vim in foreground
	w.proc(100, 1, 100, 110, "ttys001", "zsh", t0.Add(-time.Hour))
	w.proc(110, 100, 110, 110, "ttys001", "nvim", t0.Add(-time.Minute), "nvim", "a.go")
	// pane 2: headless claude without pane file (started before install) → program
	w.proc(200, 1, 200, 210, "ttys002", "zsh", t0.Add(-time.Hour))
	w.proc(210, 200, 210, 210, "ttys002", "claude", t0.Add(-time.Minute), "claude", "-p", "go")
	// pane 3: interactive claude without pane file → program (not resumable without a session id)
	w.proc(300, 1, 300, 310, "ttys003", "zsh", t0.Add(-time.Hour))
	w.proc(310, 300, 310, 310, "ttys003", "claude", t0.Add(-time.Minute), "claude")
	// pane 4: pipeline job; leader first, then by start time
	w.proc(400, 1, 400, 410, "ttys004", "zsh", t0.Add(-time.Hour))
	w.proc(412, 400, 410, 410, "ttys004", "grep", t0.Add(-time.Minute), "grep", "x")
	w.proc(410, 400, 410, 410, "ttys004", "tail", t0.Add(-time.Minute), "tail", "-f", "log")
	// pane 5: subshell in foreground is still a shell
	w.proc(500, 1, 500, 510, "ttys005", "zsh", t0.Add(-time.Hour))
	w.proc(510, 500, 510, 510, "ttys005", "bash", t0.Add(-time.Minute))
	in := w.inputs()
	in.Mux = []model.MuxState{{Socket: "/s", Sessions: []model.MuxSession{{Name: "m", Windows: []model.MuxWindow{{Panes: []model.MuxPane{
		{ID: "%1", PID: 100, TTY: "ttys001"}, {ID: "%2", PID: 200, TTY: "ttys002"}, {ID: "%3", PID: 300, TTY: "ttys003"},
		{ID: "%4", PID: 400, TTY: "ttys004"}, {ID: "%5", PID: 500, TTY: "ttys005"},
	}}}}}}}
	in.ShellFiles = map[string]model.ShellState{"U1": {PID: 100}, "U2": {PID: 200}, "U3": {PID: 300}, "U4": {PID: 400}, "U5": {PID: 500}}
	s := Merge(in)
	want := map[string]string{"U1": model.KindEditor, "U2": model.KindHeadless, "U3": model.KindProgram,
		"U4": model.KindProgram, "U5": model.KindShell}
	for u, k := range want {
		if s.Programs[u].Kind != k {
			t.Errorf("%s: kind %q want %q (%+v)", u, s.Programs[u].Kind, k, s.Programs[u])
		}
	}
	if j := s.Programs["U4"].Job; len(j) != 2 || j[0].PID != 410 || j[1].PID != 412 {
		t.Errorf("job order %+v", j)
	}
}

func TestMergeTerminalTmuxClientAttach(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 120, "ttys010", "zsh", t0.Add(-time.Hour))
	w.proc(120, 100, 120, 120, "ttys010", "tmux", t0.Add(-time.Hour), "tmux", "attach")
	w.proc(200, 1, 200, 200, "ttys011", "zsh", t0.Add(-time.Hour))
	in := w.inputs()
	in.Canon = func(s string) string {
		if s == "/tmp/tmux-501/default" {
			return "/private/tmp/tmux-501/default"
		}
		return s
	}
	in.Mux = []model.MuxState{{Socket: "/tmp/tmux-501/default", Clients: []model.MuxClient{{TTY: "ttys010", Session: "work", ControlMode: true}},
		Sessions: []model.MuxSession{{Name: "work"}}}}
	in.Terminal = &model.TerminalState{App: "iterm2", Windows: []model.Window{{ID: "w1", Tabs: []model.Tab{
		{ID: "t1", Root: &model.SplitNode{Vertical: true, Children: []*model.SplitNode{
			{Session: &model.TermSession{ID: "S-A", TTY: "ttys010"}},
			{Session: &model.TermSession{ID: "S-B", TTY: "ttys011"}},
			{Session: &model.TermSession{ID: "S-C", TTY: "ttys099"}}, // nothing known
		}}}}}}}
	in.ShellFiles = map[string]model.ShellState{"UA": {PID: 100}, "UB": {PID: 200, ITermID: "w0t0p1:S-B"}}
	s := Merge(in)
	if s.Mux[0].Socket != "/private/tmp/tmux-501/default" {
		t.Fatalf("socket not canonical: %s", s.Mux[0].Socket)
	}
	leaves := s.Terminal.Windows[0].Tabs[0].Root.Leaves()
	a, b, c := leaves[0], leaves[1], leaves[2]
	if a.PaneUUID != "UA" || a.TmuxSession != "work" || !a.TmuxCC || a.TmuxSocket != "/private/tmp/tmux-501/default" {
		t.Fatalf("attach leaf %+v", a)
	}
	if s.Programs["UA"].Kind != model.KindShell {
		t.Fatalf("attached tab program %+v", s.Programs["UA"])
	}
	// a pane with no shell integration gets a stable identity from its location
	if b.PaneUUID != "UB" || b.TmuxSession != "" || c.PaneUUID != locationID("term|iterm2|S-C") {
		t.Fatalf("b %+v c %+v", b, c)
	}
	// Merge must not modify the caller's terminal tree.
	if in.Terminal.Windows[0].Tabs[0].Root.Leaves()[0].PaneUUID != "" {
		t.Fatal("input terminal mutated")
	}
}

func TestMergeTerminalITermIDFallbackAndPaneFileMatch(t *testing.T) {
	w := &world{}
	w.proc(300, 1, 300, 300, "ttys020", "claude", t0.Add(-time.Hour))
	in := w.inputs()
	in.Terminal = &model.TerminalState{Windows: []model.Window{{Tabs: []model.Tab{
		{Root: &model.SplitNode{Session: &model.TermSession{ID: "SID-1", TTY: "ttys020"}}},
		{Root: &model.SplitNode{Session: &model.TermSession{ID: "SID-2", TTY: "ttys021"}}},
	}}}}
	// pane 1: no shell file, but a pane file with a live claude in this iTerm session
	in.PaneFiles = map[string]model.PaneRecord{"P1": {Location: model.PaneLocation{ITermSession: "w0t0p0:SID-1"}, UpdatedAt: t0,
		Claude: &model.ClaudeSession{SessionID: "S", PID: 300, StartedAt: t0.Add(-time.Hour)}}}
	// pane 2: shell file matched by iTerm session id suffix
	in.ShellFiles = map[string]model.ShellState{"P2": {PID: 999, ITermID: "w0t1p0:SID-2"}}
	s := Merge(in)
	l := s.Terminal.Windows[0].Tabs
	if l[0].Root.Session.PaneUUID != "P1" || s.Programs["P1"].Kind != model.KindClaude || s.Panes["P1"].Claude == nil {
		t.Fatalf("p1 %+v %+v", l[0].Root.Session, s.Programs)
	}
	if l[1].Root.Session.PaneUUID != "P2" {
		t.Fatalf("p2 %+v", l[1].Root.Session)
	}
}

func TestMergeHeadlessClaudeRecord(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 300, "ttys001", "zsh", t0.Add(-time.Hour))
	w.proc(300, 100, 300, 300, "ttys001", "claude", t0.Add(-time.Minute), "claude", "-p", "x")
	in := w.inputs()
	in.Mux = tmuxOne("%1", 100, "ttys001")
	in.ShellFiles = map[string]model.ShellState{"U1": {PID: 100}}
	in.PaneFiles = map[string]model.PaneRecord{"U1": {Claude: &model.ClaudeSession{SessionID: "S", PID: 300, Headless: true, StartedAt: t0}}}
	s := Merge(in)
	if pr := s.Programs["U1"]; pr.Kind != model.KindHeadless || len(pr.Job) != 1 || pr.Job[0].PID != 300 {
		t.Fatalf("%+v", pr)
	}
}

func TestMergeEmpty(t *testing.T) {
	s := Merge(Inputs{ID: "x"})
	if s.ID != "x" || s.SchemaVersion != model.SchemaVersion || s.Terminal != nil || len(s.Mux) != 0 {
		t.Fatalf("%+v", s)
	}
	if cloneTree(nil) != nil {
		t.Fatal("cloneTree(nil)")
	}
}

func BenchmarkMerge(b *testing.B) {
	w := &world{}
	var panes []model.MuxPane
	shells := map[string]model.ShellState{}
	for i := 0; i < 30; i++ {
		pid := 1000 + i*10
		tty := "ttys" + string(rune('a'+i))
		w.proc(pid, 1, pid, pid, tty, "zsh", t0)
		panes = append(panes, model.MuxPane{ID: "%" + tty, PID: pid, TTY: tty})
		shells["U"+tty] = model.ShellState{PID: pid}
	}
	in := w.inputs()
	in.Mux = []model.MuxState{{Socket: "/s", Sessions: []model.MuxSession{{Name: "m", Windows: []model.MuxWindow{{Panes: panes}}}}}}
	in.ShellFiles = shells
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = Merge(in)
	}
}

// Panes from before install (no shell or pane file): a claude in the foreground is found in
// Claude Code's registry and resumed; every pane keeps its folder.
func TestMergeUntrackedPanesUseRegistryAndCwd(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 110, "ttys001", "zsh", t0.Add(-time.Hour))
	w.proc(110, 100, 110, 110, "ttys001", "claude", t0.Add(-time.Minute), "claude", "--resume", "old", "--permission-mode", "auto")
	w.proc(200, 1, 200, 200, "ttys002", "zsh", t0.Add(-time.Hour)) // plain shell
	w.proc(300, 1, 300, 310, "ttys003", "zsh", t0.Add(-time.Hour)) // claude the registry doesn't know
	w.proc(310, 300, 310, 310, "ttys003", "claude", t0.Add(-time.Minute), "claude")
	in := w.inputs()
	in.Mux = []model.MuxState{{Socket: "/s", Sessions: []model.MuxSession{{Name: "0", Windows: []model.MuxWindow{{Panes: []model.MuxPane{
		{ID: "%1", PID: 100, TTY: "ttys001", Cwd: "/repo/beacon"},
		{ID: "%2", PID: 200, TTY: "ttys002", Cwd: "/repo/other"},
		{ID: "%3", PID: 300, TTY: "ttys003", Cwd: "/repo/third"},
	}}}}}}}
	in.ClaudeSession = func(pid int, started time.Time, argv []string) (*model.ClaudeSession, string) {
		if pid != 110 || !started.Equal(t0.Add(-time.Minute)) || len(argv) == 0 {
			return nil, ""
		}
		return &model.ClaudeSession{SessionID: "c02d9741", Cwd: "/repo/beacon", Args: []string{"claude"}, PermissionMode: "auto"}, model.StateWorking
	}
	s := Merge(in)
	panes := s.Mux[0].Sessions[0].Windows[0].Panes
	u1, u2, u3 := panes[0].PaneUUID, panes[1].PaneUUID, panes[2].PaneUUID
	if u1 != locationID("tmux|/s|%1") || u2 == "" || u3 == "" || u1 == u2 {
		t.Fatalf("pane ids %q %q %q", u1, u2, u3)
	}
	r := s.Panes[u1]
	if s.Programs[u1].Kind != model.KindClaude || r.Claude == nil || r.Claude.SessionID != "c02d9741" ||
		r.Claude.PID != 110 || r.Activity == nil || r.Activity.State != model.StateWorking || r.Location.TmuxPane != "%1" {
		t.Fatalf("claude pane: program %+v record %+v", s.Programs[u1], r)
	}
	if s.Programs[u2].Kind != model.KindShell || s.Shells[u2].Cwd != "/repo/other" || s.Shells[u1].Cwd != "/repo/beacon" {
		t.Fatalf("shells %+v programs %+v", s.Shells, s.Programs)
	}
	if s.Programs[u3].Kind != model.KindProgram {
		t.Fatalf("unknown claude must stay a program: %+v", s.Programs[u3])
	}
	// same pane, next snapshot: same identity
	if again := Merge(in); again.Mux[0].Sessions[0].Windows[0].Panes[0].PaneUUID != u1 {
		t.Fatal("location id not stable")
	}
}

// claude under a wrapper in the same job (`zsh -c "claude …; exec zsh"`) is still found.
func TestMergeRegistryClaudeUnderWrapper(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 110, "ttys001", "tmux", t0.Add(-time.Hour), "zsh", "-c", "claude --resume x; exec zsh")
	w.proc(110, 100, 110, 110, "ttys001", "zsh", t0.Add(-time.Hour), "zsh", "-c", "claude --resume x; exec zsh")
	w.proc(111, 110, 110, 110, "ttys001", "claude", t0.Add(-time.Hour), "claude", "--resume", "x")
	in := w.inputs()
	in.Mux = tmuxOne("%1", 100, "ttys001")
	in.ClaudeSession = func(pid int, _ time.Time, _ []string) (*model.ClaudeSession, string) {
		if pid == 111 {
			return &model.ClaudeSession{SessionID: "x", Cwd: "/r"}, ""
		}
		return nil, ""
	}
	s := Merge(in)
	u := s.Mux[0].Sessions[0].Windows[0].Panes[0].PaneUUID
	if s.Programs[u].Kind != model.KindClaude || s.Panes[u].Claude == nil || s.Panes[u].Claude.PID != 111 {
		t.Fatalf("program %+v record %+v", s.Programs[u], s.Panes[u])
	}
}

// A tab attached to tmux whose pane file names a live claude running inside tmux (identity
// inherited by the tmux server) must not resume that session in the tab as well.
func TestMergeAttachedTabDropsForeignClaude(t *testing.T) {
	w := &world{}
	w.proc(100, 1, 100, 110, "ttys003", "zsh", t0.Add(-time.Hour))
	w.proc(110, 100, 110, 110, "ttys003", "tmux", t0.Add(-time.Hour), "tmux", "attach", "-t", "0")
	w.proc(500, 1, 500, 500, "ttys010", "claude", t0.Add(-time.Minute), "claude")
	in := w.inputs()
	in.Mux = []model.MuxState{{Socket: "/s", Clients: []model.MuxClient{{TTY: "ttys003", Session: "0"}},
		Sessions: []model.MuxSession{{Name: "0"}}}}
	in.Terminal = &model.TerminalState{App: "iterm2", Windows: []model.Window{{ID: "w1", Tabs: []model.Tab{
		{ID: "t1", Root: &model.SplitNode{Session: &model.TermSession{ID: "S-A", TTY: "ttys003"}}}}}}}
	in.ShellFiles = map[string]model.ShellState{"UTAB": {PID: 100, TTY: "ttys003"}}
	in.PaneFiles = map[string]model.PaneRecord{"UTAB": {PaneUUID: "UTAB",
		Claude: &model.ClaudeSession{SessionID: "inside-tmux", PID: 500, StartedAt: t0.Add(-time.Minute)}}}
	s := Merge(in)
	if r := s.Panes["UTAB"]; r.Claude != nil {
		t.Fatalf("attached tab kept tmux's claude: %+v", r.Claude)
	}
}
