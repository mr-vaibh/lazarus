package restore

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
)

const sock = "/private/tmp/tmux-501/default"

func tmuxSnap(sessions ...model.MuxSession) *model.Snapshot {
	return &model.Snapshot{ID: "S1", Mux: []model.MuxState{{Socket: sock, Sessions: sessions}}}
}

func TestTmuxFreshServerExactIndexesAndGaps(t *testing.T) {
	s := tmuxSnap(model.MuxSession{Name: "work", Created: 1, Windows: []model.MuxWindow{
		win("@3", 7, "seven", pane("%3", 0, "U3", "/w")),
		win("@1", 1, "one", pane("%1", 0, "U1", "/w"), pane("%2", 1, "U2", "/w")),
		win("@2", 3, "three", pane("%4", 0, "U4", "/w")),
	}})
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	if len(p.Mux) != 1 || p.Mux[0].Live {
		t.Fatalf("mux plans %+v", p.Mux)
	}
	a := argvs(p.Mux[0])
	ns := indexOf(a, "new-session -d -s work -x 120 -y 40 -c /w -e LAZARUS_PANE_UUID=U1 -e LAZARUS_RESTORE=U1")
	mv := indexOf(a, "move-window -s work: -t work:1")
	sp := indexOf(a, "split-window -d -t work:1.0 -c /w -e LAZARUS_PANE_UUID=U2")
	w3 := indexOf(a, "new-window -d -t work:3 -c /w -e LAZARUS_PANE_UUID=U4")
	w7 := indexOf(a, "new-window -d -t work:7 -c /w -e LAZARUS_PANE_UUID=U3")
	if ns < 0 || mv < 0 || sp < 0 || w3 < 0 || w7 < 0 || !(ns < mv && mv < sp && sp < w3 && w3 < w7) {
		t.Fatalf("order wrong:\n%s", strings.Join(a, "\n"))
	}
	if mvA := findAction(p.Mux[0], "move-window"); !mvA.Optional {
		t.Error("move-window must be optional (tmux says 'same index' when base-index matches)")
	}
	if !hasLine(a, "set-environment -t work -u LAZARUS_PANE_UUID") {
		t.Error("session env identity not removed")
	}
	if hasLine(a, "-n ") {
		t.Error("automatic names must not be fixed with -n")
	}
	if p.Summary.TmuxSess != 1 || p.Summary.Panes != 4 || len(p.Launches) != 4 {
		t.Fatalf("summary %+v launches %d", p.Summary, len(p.Launches))
	}
	if !hasLine(p.Commands, "tmux -S "+sock+" attach -t work") {
		t.Errorf("manual commands %v", p.Commands)
	}
}

func TestTmuxLiveServerOnlyMissingWindows(t *testing.T) {
	s := tmuxSnap(
		model.MuxSession{Name: "work", Created: 1, Windows: []model.MuxWindow{
			win("@1", 0, "a", pane("%1", 0, "U1", "/w")),
			win("@2", 1, "b", pane("%2", 0, "U2", "/w")),
			win("@3", 2, "c", pane("%3", 0, "U3", "/w")),
		}},
		model.MuxSession{Name: "gone", Created: 2, Windows: []model.MuxWindow{win("@9", 0, "x", pane("%9", 0, "U9", "/w"))}},
	)
	s.Mux[0].Buffers = []model.MuxBuffer{{Name: "buffer0", Data: "live already"}, {Name: "buffer1", Data: "restore me"}}
	s.Mux[0].ServerOptions = map[string]string{"escape-time": "0"}
	live := Live{Mux: map[string]*model.MuxState{sock: {Socket: sock,
		Sessions: []model.MuxSession{{Name: "work", Windows: []model.MuxWindow{{Index: 0}, {Index: 2}}}},
		Buffers:  []model.MuxBuffer{{Name: "buffer0"}}}}}
	p := BuildPlan(s, live, testOpts(), newWorld("/w"))
	a := argvs(p.Mux[0])
	if !p.Mux[0].Live {
		t.Fatal("server should be live")
	}
	if hasLine(a, "new-session -d -s work") || hasLine(a, "LAZARUS_PANE_UUID=U1") || hasLine(a, "LAZARUS_PANE_UUID=U3") {
		t.Fatalf("recreated live parts:\n%s", strings.Join(a, "\n"))
	}
	if !hasLine(a, "new-window -d -t work:1 -c /w -e LAZARUS_PANE_UUID=U2") || !hasLine(a, "new-session -d -s gone") {
		t.Fatalf("missing parts not created:\n%s", strings.Join(a, "\n"))
	}
	if hasLine(a, "escape-time") || hasLine(a, "-b buffer0") || !hasLine(a, "set-buffer -b buffer1 -- restore me") {
		t.Fatalf("server options / buffers on a live server:\n%s", strings.Join(a, "\n"))
	}
	if launchFor(p, "U1") != nil || launchFor(p, "U3") != nil || launchFor(p, "U2") == nil {
		t.Fatal("launches must exist only for recreated panes")
	}
	if !hasLine(p.Summary.Reattached, "tmux session work") || p.Summary.TmuxSess != 1 {
		t.Fatalf("summary %+v", p.Summary)
	}
	// work session tail (options, select-window) is not touched on a live session
	if hasLine(a, "select-window -t work:") {
		t.Error("live session's active window changed")
	}
}

func TestTmuxGroupedSessionsAndLinkedWindows(t *testing.T) {
	shared := []model.MuxWindow{win("@1", 0, "a", pane("%1", 0, "U1", "/w")), win("@2", 1, "b", pane("%2", 0, "U2", "/w"))}
	linked := win("@1", 5, "a", pane("%1", 0, "U1", "/w"))
	linked.Linked = true
	shared[0].Linked = true
	s := tmuxSnap(
		model.MuxSession{Name: "main", Created: 1, Group: "main", Windows: shared},
		model.MuxSession{Name: "main-2", Created: 2, Group: "main", Windows: shared},
		model.MuxSession{Name: "side", Created: 3, Windows: []model.MuxWindow{win("@7", 0, "s", pane("%7", 0, "U7", "/w")), linked}},
	)
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	a := argvs(p.Mux[0])
	if !hasLine(a, "new-session -d -s main-2 -t main") {
		t.Fatalf("group member:\n%s", strings.Join(a, "\n"))
	}
	if strings.Count(strings.Join(a, "\n"), "LAZARUS_PANE_UUID=U1") != 1 || strings.Count(strings.Join(a, "\n"), "LAZARUS_PANE_UUID=U2") != 1 {
		t.Fatalf("grouped windows recreated twice:\n%s", strings.Join(a, "\n"))
	}
	if !hasLine(a, "link-window -d -s main:0 -t side:5") {
		t.Fatalf("link:\n%s", strings.Join(a, "\n"))
	}
	if p.Summary.TmuxSess != 3 || len(p.Launches) != 3 {
		t.Fatalf("summary %+v launches %d", p.Summary, len(p.Launches))
	}
	// live leader, missing member → member is created against the live leader, nothing else
	live := Live{Mux: map[string]*model.MuxState{sock: {Sessions: []model.MuxSession{
		{Name: "main", Windows: []model.MuxWindow{{Index: 0}, {Index: 1}}}, {Name: "side", Windows: []model.MuxWindow{{Index: 0}, {Index: 5}}}}}}}
	p = BuildPlan(s, live, testOpts(), newWorld("/w"))
	a = argvs(p.Mux[0])
	if len(a) == 0 || !strings.HasPrefix(a[0], "new-session -d -s main-2 -t main") || hasLine(a, "new-window") {
		t.Fatalf("live leader:\n%s", strings.Join(a, "\n"))
	}
	// live member too → nothing at all for the server
	live.Mux[sock].Sessions = append(live.Mux[sock].Sessions, model.MuxSession{Name: "main-2"})
	p = BuildPlan(s, live, testOpts(), newWorld("/w"))
	if len(p.Mux) != 0 {
		t.Fatalf("expected no tmux actions, got %v", argvs(p.Mux[0]))
	}
}

func TestTmuxNamesZoomOptionsTitles(t *testing.T) {
	w := win("@1", 0, "hand-set", pane("%1", 0, "U1", "/w"), pane("%2", 1, "U2", "/w"))
	w.AutomaticRename = false
	w.Zoomed = true
	w.Panes[0].Title = "build logs"
	w.Panes[1].Title = "MacBook-Pro.local" // tmux default: not restored
	w.Panes[1].Active = true
	w.Panes[1].Options = map[string]string{"remain-on-exit": "on"}
	w.Options = map[string]string{"synchronize-panes": "on", "automatic-rename": "off"}
	w.Layout = "5e3b,200x50,0,0{100x50,0,0,1,99x50,101,0,2}"
	auto := win("@2", 1, "zsh", pane("%3", 0, "U3", "/w"))
	auto.Active = true
	w.Last = true
	s := tmuxSnap(model.MuxSession{Name: "work", Windows: []model.MuxWindow{w, auto},
		Options: map[string]string{"status": "off"}, Env: map[string]string{"FOO": "bar", "GITHUB_TOKEN": "zzz"}})
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	a := argvs(p.Mux[0])
	for _, want := range []string{
		"new-session -d -s work -x 200 -y 50 -c /w -n hand-set",
		"set-option -w -t work:0 automatic-rename off",
		"select-layout -t work:0 5e3b,200x50,0,0{100x50,0,0,1,99x50,101,0,2}",
		"select-pane -t work:0.0 -T build logs",
		"set-option -p -t work:0.1 remain-on-exit on",
		"set-option -w -t work:0 synchronize-panes on",
		"select-pane -t work:0.1",
		"resize-pane -Z -t work:0",
		"new-window -d -t work:1 -c /w -e",
		"set-option -t work status off",
		"set-environment -t work FOO bar",
		"select-window -t work:0",
		"select-window -t work:1",
	} {
		if !hasLine(a, want) {
			t.Errorf("missing %q", want)
		}
	}
	if hasLine(a, "MacBook-Pro.local") || hasLine(a, "GITHUB_TOKEN") || hasLine(a, "-n zsh") ||
		strings.Count(strings.Join(a, "\n"), "automatic-rename") != 1 || hasLine(a, "set-option -w -t work:1 automatic-rename") {
		t.Errorf("unexpected:\n%s", strings.Join(a, "\n"))
	}
	// layout is applied after the splits, zoom after the active pane, last window before active window
	if indexOf(a, "select-layout -t work:0 5e3b") < indexOf(a, "split-window") ||
		indexOf(a, "resize-pane -Z") < indexOf(a, "select-pane -t work:0.1") ||
		indexOf(a, "select-window -t work:0") > indexOf(a, "select-window -t work:1") {
		t.Errorf("order:\n%s", strings.Join(a, "\n"))
	}
}

func TestTmuxBuffersSkipSecrets(t *testing.T) {
	s := tmuxSnap(model.MuxSession{Name: "w", Windows: []model.MuxWindow{win("@1", 0, "a", pane("%1", 0, "U1", "/w"))}})
	tok := "ghp_" + strings.Repeat("aB3d", 9)
	s.Mux[0].Buffers = []model.MuxBuffer{{Name: "buffer2", Data: "newest"}, {Name: "buffer1", Data: "export X=" + tok}, {Name: "buffer0", Data: "oldest\nline"}}
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	a := argvs(p.Mux[0])
	if hasLine(a, tok) || hasLine(a, "buffer1") {
		t.Fatal("secret buffer restored")
	}
	if indexOf(a, "set-buffer -b buffer0") > indexOf(a, "set-buffer -b buffer2") || indexOf(a, "set-buffer -b buffer2") < 0 {
		t.Fatalf("buffer order (oldest first so newest is on top):\n%s", strings.Join(a, "\n"))
	}
}

func TestTmuxPaneWithoutUUIDGetsDerivedOne(t *testing.T) {
	s := tmuxSnap(model.MuxSession{Name: "w", Windows: []model.MuxWindow{win("@1", 0, "a", pane("%1", 0, "", ""))}})
	p := BuildPlan(s, Live{}, testOpts(), newWorld())
	u := DerivedUUID("S1", sock, "%1")
	if launchFor(p, u) == nil || !hasLine(argvs(p.Mux[0]), "-c ~ -e LAZARUS_PANE_UUID="+u) {
		t.Fatalf("derived uuid %s not used: %v", u, argvs(p.Mux[0]))
	}
	if !strings.Contains(u, "-") || len(u) != 36 || DerivedUUID("S1", sock, "%1") != u || DerivedUUID("S2", sock, "%1") == u {
		t.Fatalf("bad derived uuid %q", u)
	}
	// a window without panes is skipped, not a crash
	s = tmuxSnap(model.MuxSession{Name: "w", Windows: []model.MuxWindow{{ID: "@1", Index: 0}}})
	_ = BuildPlan(s, Live{}, testOpts(), newWorld())
}

func TestCwdFallbackBannerAndWarning(t *testing.T) {
	s := tmuxSnap(model.MuxSession{Name: "w", Windows: []model.MuxWindow{win("@1", 0, "a", pane("%1", 0, "U1", "/old"))}})
	s.Shells = map[string]model.ShellState{"U1": {Shell: "zsh", Cwd: "/home/me/repo/deleted/sub", Env: map[string]string{"A": "1"}}}
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/home/me", "/home/me/repo"))
	if !hasLine(argvs(p.Mux[0]), "-c /home/me/repo -e") {
		t.Fatalf("pane not started in nearest parent: %v", argvs(p.Mux[0]))
	}
	l := launchFor(p, "U1")
	if !hasLine(l.Script, "echo 'Lazarus: /home/me/repo/deleted/sub no longer exists; opened /home/me/repo instead'") ||
		!hasLine(l.Script, "cd -- /home/me/repo") || !hasLine(l.Script, "export A=1") {
		t.Fatalf("script %q", l.Script)
	}
	if !hasLine(p.Warnings, "missing directory /home/me/repo/deleted/sub") {
		t.Fatalf("warnings %v", p.Warnings)
	}
	// nothing exists at all → "/"
	p = BuildPlan(s, Live{}, testOpts(), newWorld())
	if !hasLine(launchFor(p, "U1").Script, "cd -- /") {
		t.Fatalf("root fallback %v", launchFor(p, "U1").Script)
	}
}

func TestScrollAndCopyModeLines(t *testing.T) {
	pn := pane("%1", 0, "U1", "/w")
	pn.Scroll = &model.Scroll{Chunks: []string{"abc"}, Lines: 3}
	pn.InMode, pn.ScrollPos = true, 42
	s := tmuxSnap(model.MuxSession{Name: "w", Windows: []model.MuxWindow{win("@1", 0, "a", pn)}})
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	l := launchFor(p, "U1")
	if !hasLine(l.Script, "command cat -- /state/restore/U1.scroll") || !hasLine(l.Prompt, "goto-line 42") || l.Scroll == nil {
		t.Fatalf("%+v", l)
	}
}

// ---- programs and agents ----

func claudePane(uuid, sid, state string) model.PaneRecord {
	return model.PaneRecord{PaneUUID: uuid, Claude: &model.ClaudeSession{SessionID: sid, Cwd: "/w", PID: 4000,
		Args: []string{"claude", "--model", "opus"}, PermissionMode: "acceptEdits"},
		Activity: &model.Activity{State: state, PromptExcerpt: "do the thing",
			InFlightTools: map[string]model.ToolCall{"t1": {ID: "t1", Name: "Bash", Summary: "go test ./..."}}}}
}

func singlePane(uuid string) *model.Snapshot {
	return &model.Snapshot{ID: "S1", Mux: []model.MuxState{{Socket: sock, Sessions: []model.MuxSession{{Name: "w",
		Windows: []model.MuxWindow{win("@1", 0, "a", pane("%1", 0, uuid, "/w"))}}}}},
		Panes: map[string]model.PaneRecord{}, Programs: map[string]model.PaneProgram{}}
}

func TestClaudeResumeContinueIdleWaiting(t *testing.T) {
	cases := []struct {
		state              string
		cont, wait, unsent bool
	}{
		{model.StateWorking, true, false, false},
		{model.StateWaitingForMe, true, true, false},
		{model.StateIdle, false, false, true},
	}
	for _, tc := range cases {
		s := singlePane("U1")
		s.Panes["U1"] = claudePane("U1", "sess-1", tc.state)
		s.Programs["U1"] = model.PaneProgram{Kind: model.KindClaude}
		o := testOpts()
		o.Transcripts["sess-1"] = true
		o.UnsentInput = map[string]string{"U1": "half typed"}
		p := BuildPlan(s, Live{}, o, newWorld("/w"))
		l := launchFor(p, "U1")
		if l.Kind != model.KindClaude || l.Agent == nil || l.Agent.Continue != tc.cont || l.Agent.Waiting != tc.wait {
			t.Fatalf("%s: launch %+v agent %+v", tc.state, l, l.Agent)
		}
		if !hasLine(l.Prompt, `eval "$(/usr/local/bin/lazarus launch-cmd U1)"`) {
			t.Errorf("%s: prompt %v", tc.state, l.Prompt)
		}
		if (l.Agent.UnsentInput != "") != tc.unsent {
			t.Errorf("%s: unsent %q", tc.state, l.Agent.UnsentInput)
		}
		if tc.cont {
			if !strings.Contains(l.Agent.Briefing, "do the thing") || !strings.Contains(l.Agent.Briefing, "Bash (go test ./...)") ||
				!strings.Contains(l.Agent.Briefing, "2026-12-19 10:00:00 UTC") {
				t.Errorf("briefing %q", l.Agent.Briefing)
			}
			if len(p.Summary.Continued) != 1 {
				t.Errorf("continued %v", p.Summary.Continued)
			}
		} else if l.Agent.Briefing != "" || len(p.Summary.Continued) != 0 {
			t.Errorf("idle session continued")
		}
		if (len(p.Summary.NeedsYou) == 1) != tc.wait {
			t.Errorf("%s: needs you %v", tc.state, p.Summary.NeedsYou)
		}
		cmd := ResumeArgv(o.Agent, l.Agent, l.Agent.Briefing)
		j := strings.Join(cmd, " ")
		if !strings.HasPrefix(j, "claude --resume sess-1 --model opus --permission-mode acceptEdits") || hasLine(cmd, "--continue") {
			t.Errorf("resume argv %q", cmd)
		}
		if !hasLine(p.Commands, "cd /w && claude --resume sess-1") {
			t.Errorf("manual commands %v", p.Commands)
		}
	}
}

func TestClaudeEndedOrClosedNotResumed(t *testing.T) {
	s := singlePane("U1")
	r := claudePane("U1", "sess", model.StateEnded)
	s.Panes["U1"] = r
	p := BuildPlan(s, Live{}, testOpts(), newWorld("/w"))
	if l := launchFor(p, "U1"); l.Agent != nil || l.Kind != model.KindShell {
		t.Fatalf("ended session resumed: %+v", l)
	}
	now := testNow
	r = claudePane("U1", "sess", model.StateWorking)
	r.ClosedAt = &now
	s.Panes["U1"] = r
	if l := launchFor(BuildPlan(s, Live{}, testOpts(), newWorld("/w")), "U1"); l.Agent != nil {
		t.Fatal("closed pane resumed")
	}
	// the pane now runs something else (e.g. vim): claude is not resumed
	s.Panes["U1"] = claudePane("U1", "sess", model.StateWorking)
	s.Programs["U1"] = model.PaneProgram{Kind: model.KindEditor, Job: []model.Process{{Argv: []string{"nvim", "x"}}}}
	if l := launchFor(BuildPlan(s, Live{}, testOpts(), newWorld("/w")), "U1"); l.Agent != nil || l.Kind != model.KindEditor {
		t.Fatalf("editor pane: %+v", l)
	}
}

func TestClaudeAliveIsReattachedNotResumed(t *testing.T) {
	s := singlePane("U1")
	s.Panes["U1"] = claudePane("U1", "sess-alive", model.StateWorking)
	o := testOpts()
	o.Transcripts["sess-alive"] = true
	p := BuildPlan(s, Live{ClaudeAlive: map[string]bool{"U1": true}}, o, newWorld("/w"))
	l := launchFor(p, "U1")
	if l.Agent != nil || len(l.Prompt) != 0 || len(p.Summary.Continued) != 0 || p.Summary.Claude != 0 {
		t.Fatalf("live claude resumed again: %+v %+v", l, p.Summary)
	}
	if !hasLine(p.Summary.Reattached, "claude sess-ali") {
		t.Fatalf("reattached %v", p.Summary.Reattached)
	}
}

func TestClaudeMissingTranscript(t *testing.T) {
	s := singlePane("U1")
	s.Panes["U1"] = claudePane("U1", "sess-x", model.StateWorking)
	o := testOpts() // no transcripts
	p := BuildPlan(s, Live{}, o, newWorld("/w"))
	l := launchFor(p, "U1")
	if l.Agent == nil || l.Agent.Continue || l.Agent.Transcript {
		t.Fatalf("%+v", l.Agent)
	}
	if !hasLine(p.Warnings, "transcript missing") {
		t.Fatalf("warnings %v", p.Warnings)
	}
	cmd := ResumeArgv(o.Agent, l.Agent, "")
	if strings.Join(cmd, " ") != "claude --model opus" {
		t.Fatalf("plain claude expected, got %q", cmd)
	}
	if got := ResumeArgv(o.Agent, l.Agent, "hi"); strings.Join(got, " ") != "claude --model opus -- hi" {
		t.Fatalf("got %q", got)
	}
	// without an adapter, a transcript still resumes by id
	l.Agent.Transcript = true
	if got := ResumeArgv(nil, l.Agent, ""); strings.Join(got, " ") != "claude --resume sess-x --model opus" {
		t.Fatalf("got %q", got)
	}
	if got := ResumeArgv(nil, &AgentLaunch{SessionID: "z"}, ""); strings.Join(got, " ") != "claude" {
		t.Fatalf("got %q", got)
	}
}

func TestClaudeMissingCwdWarns(t *testing.T) {
	s := singlePane("U1")
	r := claudePane("U1", "sess", model.StateIdle)
	r.Claude.Cwd = "/w/deleted-repo"
	s.Panes["U1"] = r
	o := testOpts()
	o.Transcripts["sess"] = true
	p := BuildPlan(s, Live{}, o, newWorld("/w"))
	if l := launchFor(p, "U1"); l.Agent.Cwd != "/w" {
		t.Fatalf("cwd %q", l.Agent.Cwd)
	}
	if !hasLine(p.Warnings, "/w/deleted-repo no longer exists") {
		t.Fatalf("warnings %v", p.Warnings)
	}
}

func TestClaudeHeadless(t *testing.T) {
	s := singlePane("U1")
	r := claudePane("U1", "sess-h", model.StateWorking)
	r.Claude.Headless = true
	r.Claude.Args = []string{"claude", "-p", "--output-format", "json"}
	s.Panes["U1"] = r
	s.Programs["U1"] = model.PaneProgram{Kind: model.KindHeadless}
	o := testOpts()
	o.Transcripts["sess-h"] = true
	p := BuildPlan(s, Live{}, o, newWorld("/w"))
	l := launchFor(p, "U1")
	if l.Kind != model.KindHeadless || l.Agent == nil || !l.Agent.Continue || l.Agent.UnsentInput != "" {
		t.Fatalf("%+v %+v", l, l.Agent)
	}
	if j := strings.Join(ResumeArgv(o.Agent, l.Agent, "B"), " "); !strings.HasPrefix(j, "claude --resume sess-h -p --output-format json") || !strings.HasSuffix(j, "-- B") {
		t.Fatalf("headless argv %q", j)
	}
	// finished headless run → banner, not re-run
	r.Activity.State = model.StateIdle
	s.Panes["U1"] = r
	p = BuildPlan(s, Live{}, o, newWorld("/w"))
	l = launchFor(p, "U1")
	if l.Agent != nil || !hasLine(l.Prompt, "was not in progress; not re-run") {
		t.Fatalf("idle headless: %+v", l)
	}
}

func TestContinueSafetyRules(t *testing.T) {
	mk := func(o Options) *Plan {
		s := singlePane("U1")
		s.Panes["U1"] = claudePane("U1", "sess", model.StateWorking)
		o.Transcripts = map[string]bool{"sess": true}
		return BuildPlan(s, Live{}, o, newWorld("/w"))
	}
	// once per crash
	o := testOpts()
	o.PrevContinue = []policy.ContinueRecord{{SnapshotID: "S1", SessionID: "sess", ContinuedAt: testCrash.Add(-time.Hour)}}
	if p := mk(o); launchFor(p, "U1").Agent.Continue || len(p.Summary.Continued) != 0 {
		t.Fatal("continued twice for the same snapshot")
	}
	// loop
	o = testOpts()
	o.PrevContinue = []policy.ContinueRecord{{SnapshotID: "S0", SessionID: "sess", ContinuedAt: testCrash.Add(-time.Minute)}}
	if p := mk(o); launchFor(p, "U1").Agent.Continue || !hasLine(p.Warnings, "crashed again within 2 minutes") {
		t.Fatalf("loop not detected: %v", p.Warnings)
	}
	// stale crash
	o = testOpts()
	o.Now = testCrash.Add(25 * time.Hour)
	if p := mk(o); !p.AskStale {
		t.Fatal("stale crash not flagged")
	}
	// auto_continue off / --no-continue
	o = testOpts()
	o.Config.AutoContinue = false
	if p := mk(o); launchFor(p, "U1").Agent.Continue {
		t.Fatal("auto_continue=false ignored")
	}
	o = testOpts()
	o.NoContinue = true
	if p := mk(o); launchFor(p, "U1").Agent.Continue {
		t.Fatal("NoContinue ignored")
	}
	// --no-programs: nothing is launched in the pane
	o = testOpts()
	o.NoPrograms = true
	if p := mk(o); launchFor(p, "U1").Agent != nil || len(launchFor(p, "U1").Prompt) != 0 {
		t.Fatal("NoPrograms ignored")
	}
}

func TestClaudeBatching(t *testing.T) {
	var ws []model.MuxWindow
	s := &model.Snapshot{ID: "S1", Panes: map[string]model.PaneRecord{}}
	o := testOpts()
	for i := 0; i < 9; i++ {
		u := "U" + string(rune('a'+i))
		ws = append(ws, win("@"+u, i, "w", pane("%"+u, 0, u, "/w")))
		s.Panes[u] = claudePane(u, "sess-"+u, model.StateIdle)
		o.Transcripts["sess-"+u] = true
	}
	s.Mux = []model.MuxState{{Socket: sock, Sessions: []model.MuxSession{{Name: "w", Windows: ws}}}}
	p := BuildPlan(s, Live{}, o, newWorld("/w"))
	want := []struct {
		b  int
		at float64
	}{{0, 0}, {0, 0}, {0, 0}, {0, 0}, {1, 1.5}, {1, 1.5}, {1, 1.5}, {1, 1.5}, {2, 3}}
	for i, l := range p.Launches {
		if l.Agent.Batch != want[i].b || l.Agent.StartAt != want[i].at {
			t.Errorf("launch %d: batch %d at %.1f", i, l.Agent.Batch, l.Agent.StartAt)
		}
	}
	if p.Summary.Claude != 9 {
		t.Fatalf("claude count %d", p.Summary.Claude)
	}
	o.Config.ClaudeLaunchBatch = 0 // invalid config falls back to 4
	p = BuildPlan(s, Live{}, o, newWorld("/w"))
	if p.Launches[4].Agent.Batch != 1 {
		t.Fatal("fallback batch size")
	}
}

func TestProgramClasses(t *testing.T) {
	cases := []struct {
		argv    []string
		history string
		class   string
		want    []string
	}{
		{[]string{"npm", "run", "dev"}, "", model.ClassAutoRestart,
			[]string{"if /usr/local/bin/lazarus gate U1; then", "  npm run dev", "else", "  print -z -- 'npm run dev'", "fi"}},
		{[]string{"git", "push"}, "", model.ClassNeverAuto,
			[]string{"echo 'Lazarus: `git push` was running when power died — check before re-running (not re-run).'"}},
		{[]string{"make", "test"}, "", model.ClassReady,
			[]string{"echo 'Lazarus: `make test` was cut off mid-run — press Enter to run it again.'", "print -z -- 'make test'"}},
		// the history line (with quoting and env) is preferred when it matches the job
		{[]string{"node", "/x/vite.js"}, "PORT=3 npx vite --host", model.ClassAutoRestart,
			[]string{"if /usr/local/bin/lazarus gate U1; then", "  PORT=3 npx vite --host", "else", "  print -z -- 'PORT=3 npx vite --host'", "fi"}},
		// an unrelated history line is not used
		{[]string{"python", "train.py"}, "ls -la", model.ClassReady,
			[]string{"echo 'Lazarus: `python train.py` was cut off mid-run — press Enter to run it again.'", "print -z -- 'python train.py'"}},
	}
	for _, tc := range cases {
		s := singlePane("U1")
		s.Programs["U1"] = model.PaneProgram{Kind: model.KindProgram, Job: []model.Process{{Argv: tc.argv}}}
		o := testOpts()
		o.HistoryLast = map[string]string{"U1": tc.history}
		p := BuildPlan(s, Live{}, o, newWorld("/w"))
		l := launchFor(p, "U1")
		if l.Class != tc.class || strings.Join(l.Prompt, "\n") != strings.Join(tc.want, "\n") {
			t.Errorf("%v: class %s prompt\n%s", tc.argv, l.Class, strings.Join(l.Prompt, "\n"))
		}
	}
	// a class decided at snapshot time wins
	s := singlePane("U1")
	s.Programs["U1"] = model.PaneProgram{Kind: model.KindProgram, Class: model.ClassNeverAuto, Job: []model.Process{{Argv: []string{"npm", "run", "dev"}}}}
	if p := BuildPlan(s, Live{}, testOpts(), newWorld("/w")); len(p.Summary.NeverAuto) != 1 {
		t.Fatalf("%+v", p.Summary)
	}
	// without a shell scripter the gate's else branch is still valid shell
	o := testOpts()
	o.Shells = nil
	s.Programs["U1"] = model.PaneProgram{Kind: model.KindProgram, Job: []model.Process{{Argv: []string{"npm", "run", "dev"}}}}
	l := launchFor(BuildPlan(s, Live{}, o, newWorld("/w")), "U1")
	if l.Prompt[3] != "  :" {
		t.Fatalf("empty else branch: %q", l.Prompt)
	}
	s.Programs["U1"] = model.PaneProgram{Kind: model.KindProgram, Job: []model.Process{{Argv: []string{"git", "push"}}}}
	if l := launchFor(BuildPlan(s, Live{}, o, newWorld("/w")), "U1"); !strings.HasPrefix(l.Prompt[0], "printf '%s\\n' ") {
		t.Fatalf("fallback banner %q", l.Prompt)
	}
}

func TestEditorRestore(t *testing.T) {
	s := singlePane("U1")
	s.Programs["U1"] = model.PaneProgram{Kind: model.KindEditor, Job: []model.Process{{Argv: []string{"/usr/bin/nvim", "a.go"}}}}
	o := testOpts()
	w := newWorld("/w")
	p := BuildPlan(s, Live{}, o, w)
	if l := launchFor(p, "U1"); l.Prompt[0] != "/usr/bin/nvim a.go" {
		t.Fatalf("%q", l.Prompt)
	}
	o.Config.EditorRestore = true
	w.files["/state/vim/U1.vim"] = true
	p = BuildPlan(s, Live{}, o, w)
	if l := launchFor(p, "U1"); l.Prompt[0] != "nvim -S /state/vim/U1.vim" || l.Kind != model.KindEditor {
		t.Fatalf("%q", l.Prompt)
	}
}

func TestHistoryMatches(t *testing.T) {
	if historyMatches("x", nil) || !historyMatches("FOO=1 npm run dev", []string{"/usr/bin/npm", "run"}) ||
		historyMatches("ls", []string{"python", "x.py"}) {
		t.Fatal("historyMatches")
	}
}

func TestLayoutSize(t *testing.T) {
	cases := map[string][3]int{
		"b25f,200x50,0,0{100x50,0,0,1,99x50,101,0,2}": {200, 50, 1},
		"c0de,80x24,0,0,1": {80, 24, 1},
		"":                 {0, 0, 0},
		"nocomma":          {0, 0, 0},
		"a,80x24":          {0, 0, 0},
		"a,80,0":           {0, 0, 0},
		"a,axb,0":          {0, 0, 0},
	}
	for in, want := range cases {
		w, h, ok := layoutSize(in)
		if ok != (want[2] == 1) || (ok && (w != want[0] || h != want[1])) {
			t.Errorf("%q: %d %d %v", in, w, h, ok)
		}
	}
	if w, h := windowSize(&model.MuxWindow{Layout: "x,0x-1,0"}); w != 200 || h != 50 {
		t.Fatalf("defaults %d %d", w, h)
	}
}

func FuzzLayoutSize(f *testing.F) {
	for _, s := range []string{"b25f,200x50,0,0{100x50,0,0,1,99x50,101,0,2}", "c0de,80x24,0,0,1", "", ",", ",x,", "a,1x,", "a,x1,", "a,99999999999999999999x1,0",
		"7a5e,238x61,0,0[238x30,0,0,1,238x30,0,31{119x30,0,31,2,118x30,120,31,3}]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		w, h, ok := layoutSize(s)
		ww, wh := windowSize(&model.MuxWindow{Layout: s})
		if ww <= 0 || wh <= 0 {
			t.Fatalf("non-positive window size %dx%d for %q", ww, wh, s)
		}
		if ok && w > 0 && h > 0 && (ww != w || wh != h) {
			t.Fatalf("parsed %dx%d but window size %dx%d", w, h, ww, wh)
		}
	})
}

func TestQuote(t *testing.T) {
	cases := map[string]string{"": "''", "abc": "abc", "a b": "'a b'", "it's": `'it'\''s'`, "/x/y.z:1@%+,=": "/x/y.z:1@%+,=", "$HOME": "'$HOME'"}
	for in, want := range cases {
		if got := Quote(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if QuoteArgs([]string{"a", "b c"}) != "a 'b c'" {
		t.Fatal("QuoteArgs")
	}
}

func TestOnlyModes(t *testing.T) {
	s := singlePane("U1")
	s.Terminal = &model.TerminalState{Windows: []model.Window{{Tabs: []model.Tab{{Root: &model.SplitNode{Session: &model.TermSession{ID: "a", PaneUUID: "T1"}}}}}}}
	o := testOpts()
	o.Only = "tmux"
	if p := BuildPlan(s, Live{}, o, newWorld()); len(p.Terminal) != 0 || len(p.Mux) != 1 {
		t.Fatal("only tmux")
	}
	o.Only = "terminal"
	if p := BuildPlan(s, Live{}, o, newWorld()); len(p.Terminal) == 0 || len(p.Mux) != 0 {
		t.Fatal("only terminal")
	}
}

func TestPrintCoversEverything(t *testing.T) {
	p := &Plan{SnapshotID: "X", AskStale: true, Warnings: []string{"w1"}, Commands: []string{"tmux attach"},
		Mux: []MuxPlan{{Socket: "/s", Live: true, Actions: []MuxAction{{Argv: []string{"set-buffer", strings.Repeat("x", 300)}}}}},
		Terminal: []TerminalAction{
			{Kind: TAWindow, Ref: "w1", Tab: "t1", Session: "s1", Frame: &model.Rect{W: 10, H: 20}, Fullscreen: true, Command: []string{"a"}},
			{Kind: TATab, Ref: "t2", Window: "w1", Session: "s2"}, {Kind: TASplit, Session: "s3", Of: "s2", Vertical: true},
			{Kind: TASplit, Session: "s4", Of: "s3"}, {Kind: TALayout, Tab: "t2"}, {Kind: TASessionProps, Session: "s1", Props: &SessionProps{Name: "n"}},
			{Kind: TATabTitle, Tab: "t1", Title: "T"}, {Kind: TAWindowTitle, Window: "w1", Title: "W"}, {Kind: TASelectTab, Tab: "t1"},
			{Kind: TAFocus, Session: "s1"}, {Kind: TAKeep, Ref: "w9", LiveID: "L"}, {Kind: TAWindowFrame}},
		Launches: []Launch{{PaneUUID: "0123456789", Where: "here", Kind: "claude", Script: []string{"a\nb"}, Prompt: []string{strings.Repeat("y", 250)},
			Agent: &AgentLaunch{SessionID: "s", Continue: true, Waiting: true, UnsentInput: "typed"}}},
		Summary: Summary{Continued: []string{"c"}, NeedsYou: []string{"n"}, Restarted: []string{"r"}, Ready: []string{"y"}, NeverAuto: []string{"x"}, Reattached: []string{"z"}},
	}
	var b bytes.Buffer
	Print(&b, p)
	out := b.String()
	for _, want := range []string{"server running: only missing parts", "…", "new window w1 (tab t1, session s1) frame=0,0 10x20 fullscreen: a",
		"new tab t2 in w1", "split s3 right of s2", "split s4 below s3", "set pane sizes in tab t2", "props {Name:n", `tab t1 title "T"`,
		`window w1 title "W"`, "select tab t1", "focus session s1", "keep w9 (still open: L)", "window-frame", "[01234567] here (claude)", "a⏎b",
		"resume + auto-continue (was waiting for you)", `type back unsent input: "typed"`, "continue (1): c", "needs you (1): n", "restart (1): r",
		"ready to run (1): y", "never re-run (1): x", "already running (1): z", "older than the auto-continue limit", "warning: w1", "== by hand"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
