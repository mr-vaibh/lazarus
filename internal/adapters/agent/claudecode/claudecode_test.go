package claudecode

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

const hooksDir = "../../../../testdata/claude/hooks"

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(hooksDir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseHookEveryFixture(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(hooksDir, "*.json"))
	if len(files) < 20 {
		t.Fatalf("only %d fixtures", len(files))
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		event, _, _ := strings.Cut(name, ".")
		raw, _ := os.ReadFile(f)
		ev, err := Adapter{}.ParseHook(event, raw, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if ev.Event != event || ev.SessionID == "" || ev.Cwd == "" || ev.Time.IsZero() {
			t.Errorf("%s: %+v", name, ev)
		}
		// hook_event_name is used when no event argument is given
		ev2, _ := Adapter{}.ParseHook("", raw, nil)
		if ev2.Event != event {
			t.Errorf("%s: hook_event_name gives %q", name, ev2.Event)
		}
		// every fixture can be folded into a record without panicking
		rec := &model.PaneRecord{}
		Apply(rec, ev)
	}
}

func TestParseHookFields(t *testing.T) {
	ev, _ := Adapter{}.ParseHook("PreToolUse", fixture(t, "PreToolUse"), nil)
	if ev.ToolName != "Write" || ev.ToolUseID != "toolu_013zG5YzeemgWnS9FRDxSGoC" || ev.FilePath != "/private/tmp/claude-502/lazarus-verify/work/a.txt" ||
		ev.PermissionMode != "acceptEdits" || ev.ToolSummary != ev.FilePath {
		t.Fatalf("%+v", ev)
	}
	ev, _ = Adapter{}.ParseHook("Notification", fixture(t, "Notification"), nil)
	if ev.NotifType != "permission_prompt" || ev.Message != "Claude needs your permission" {
		t.Fatalf("%+v", ev)
	}
	ev, _ = Adapter{}.ParseHook("SubagentStop", fixture(t, "SubagentStop.internal"), nil)
	if !ev.Internal || ev.AgentID != "" {
		t.Fatalf("internal subagent: %+v", ev)
	}
	ev, _ = Adapter{}.ParseHook("SubagentStop", fixture(t, "SubagentStop"), nil)
	if ev.Internal || ev.AgentID == "" {
		t.Fatalf("real subagent: %+v", ev)
	}
	ev, _ = Adapter{}.ParseHook("PostModelSwitch", fixture(t, "PostModelSwitch"), nil)
	if ev.Model != "claude-sonnet-5-5" {
		t.Fatalf("%+v", ev)
	}
	ev, _ = Adapter{}.ParseHook("SessionStart", fixture(t, "SessionStart"), nil)
	if ev.Model != "claude-haiku-5-5" || ev.Source != "startup" {
		t.Fatalf("%+v", ev)
	}
	ev, _ = Adapter{}.ParseHook("PostToolUseFailure", fixture(t, "PostToolUseFailure"), nil)
	if !ev.ToolFailed {
		t.Fatal("failure flag")
	}
	ev, _ = Adapter{}.ParseHook("UserPromptSubmit", fixture(t, "UserPromptSubmit"), nil)
	if ev.Prompt == "" {
		t.Fatal("prompt")
	}
	// prompts are masked and cut to 500 runes
	tok := "ghp_" + strings.Repeat("aB3d", 9)
	ev, _ = Adapter{}.ParseHook("UserPromptSubmit", []byte(`{"session_id":"s","prompt":"use `+tok+` `+strings.Repeat("x", 900)+`"}`), nil)
	if strings.Contains(ev.Prompt, tok) || len([]rune(ev.Prompt)) != 501 {
		t.Fatalf("prompt %d %q", len([]rune(ev.Prompt)), ev.Prompt[:40])
	}
	if _, err := (Adapter{}).ParseHook("Stop", []byte("{"), nil); err == nil {
		t.Fatal("bad json")
	}
	// non-object tool_input is ignored
	ev, err := Adapter{}.ParseHook("PreToolUse", []byte(`{"session_id":"s","tool_name":"X","tool_input":"str"}`), nil)
	if err != nil || ev.ToolSummary != "" {
		t.Fatalf("%+v %v", ev, err)
	}
}

var forceSession string

func apply(rec *model.PaneRecord, t testing.TB, events ...string) {
	t.Helper()
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for i, name := range events {
		event, _, _ := strings.Cut(name, ".")
		ev, err := Adapter{}.ParseHook(event, fixture(t, name), nil)
		if err != nil {
			t.Fatal(err)
		}
		ev.Time = at.Add(time.Duration(i) * time.Second)
		if forceSession != "" {
			ev.SessionID = forceSession
		}
		Apply(rec, ev)
	}
}

func ev(event, sid string, mut func(*model.AgentEvent)) model.AgentEvent {
	e := model.AgentEvent{Event: event, SessionID: sid, Time: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	if mut != nil {
		mut(&e)
	}
	return e
}

func TestApplyStateMachine(t *testing.T) {
	rec := &model.PaneRecord{}
	Apply(rec, ev("SessionStart", "S", func(e *model.AgentEvent) { e.Source = "startup"; e.Cwd = "/w"; e.Model = "m1" }))
	if rec.Claude.SessionID != "S" || rec.Activity.State != model.StateIdle || rec.Claude.Cwd != "/w" || rec.Claude.Model != "m1" || rec.Claude.ModelSwitched {
		t.Fatalf("%+v", rec.Claude)
	}
	Apply(rec, ev("UserPromptSubmit", "S", func(e *model.AgentEvent) { e.Prompt = "do it"; e.PermissionMode = "plan"; e.Cwd = "/elsewhere" }))
	a := rec.Activity
	if a.State != model.StateWorking || a.PromptExcerpt != "do it" || a.TurnStartedAt == nil || rec.Claude.PermissionMode != "plan" || rec.Claude.Cwd != "/w" {
		t.Fatalf("%+v %+v", a, rec.Claude)
	}
	// three parallel tools, distinct ids, plus one without an id
	for _, id := range []string{"t1", "t2", "t3"} {
		id := id
		Apply(rec, ev("PreToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Bash"; e.ToolUseID = id; e.ToolSummary = "cmd " + id }))
	}
	Apply(rec, ev("PreToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Read" }))
	if len(a.InFlightTools) != 4 {
		t.Fatalf("in flight %v", a.InFlightTools)
	}
	Apply(rec, ev("PreToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Agent"; e.ToolUseID = "ag1"; e.ToolSummary = "explore" }))
	Apply(rec, ev("PreToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Task"; e.ToolUseID = "ag2" }))
	if len(a.InFlightSubagents) != 2 || len(a.InFlightTools) != 4 {
		t.Fatalf("subagents %v tools %v", a.InFlightSubagents, a.InFlightTools)
	}
	Apply(rec, ev("PostToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Bash"; e.ToolUseID = "t2" }))
	Apply(rec, ev("PostToolUseFailure", "S", func(e *model.AgentEvent) { e.ToolName = "Bash"; e.ToolUseID = "t3"; e.ToolFailed = true }))
	if _, ok := a.InFlightTools["t2"]; ok || len(a.InFlightTools) != 2 || a.LastCompletedTool.ID != "t3" || a.LastCompletedTool.Summary != "cmd t3" {
		t.Fatalf("after post: %v last %+v", a.InFlightTools, a.LastCompletedTool)
	}
	Apply(rec, ev("SubagentStop", "S", func(e *model.AgentEvent) { e.AgentID = "x" })) // tracked via PostToolUse(Agent)
	if len(a.InFlightSubagents) != 2 {
		t.Fatal("SubagentStop removed a subagent")
	}
	Apply(rec, ev("PostToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Agent"; e.ToolUseID = "ag1" }))
	if len(a.InFlightSubagents) != 1 || a.LastCompletedTool.Name != "Agent" {
		t.Fatalf("subagent not removed: %v", a.InFlightSubagents)
	}
	// unknown tool use id: recorded as last completed, nothing removed
	Apply(rec, ev("PostToolUse", "S", func(e *model.AgentEvent) { e.ToolName = "Grep"; e.ToolUseID = "zz" }))
	if a.LastCompletedTool.Name != "Grep" || len(a.InFlightTools) != 2 {
		t.Fatal("unknown id")
	}
	// permission prompt → waiting; the tool's completion → working again
	Apply(rec, ev("Notification", "S", func(e *model.AgentEvent) { e.NotifType = "permission_prompt"; e.Message = "needs permission" }))
	if a.State != model.StateWaitingForMe || a.Message != "needs permission" {
		t.Fatalf("%+v", a)
	}
	Apply(rec, ev("Notification", "S", func(e *model.AgentEvent) { e.NotifType = "idle_prompt" }))
	if a.State != model.StateIdle {
		t.Fatalf("idle_prompt while waiting: %s", a.State)
	}
	Apply(rec, ev("Notification", "S", func(e *model.AgentEvent) { e.NotifType = "elicitation_dialog" }))
	Apply(rec, ev("PostToolUse", "S", func(e *model.AgentEvent) { e.ToolUseID = "t1" }))
	if a.State != model.StateWorking {
		t.Fatalf("after answering: %s", a.State)
	}
	Apply(rec, ev("Notification", "S", func(e *model.AgentEvent) { e.NotifType = "idle_prompt" }))
	if a.State != model.StateWorking {
		t.Fatal("idle_prompt must not override working")
	}
	Apply(rec, ev("Stop", "S", nil))
	if a.State != model.StateIdle || a.InFlightTools != nil || a.InFlightSubagents != nil {
		t.Fatalf("stop %+v", a)
	}
	Apply(rec, ev("PostModelSwitch", "S", func(e *model.AgentEvent) { e.Model = "sonnet" }))
	if !rec.Claude.ModelSwitched || rec.Claude.Model != "sonnet" {
		t.Fatal("model switch")
	}
	Apply(rec, ev("SessionEnd", "S", func(e *model.AgentEvent) { e.Reason = "prompt_input_exit" }))
	if a.State != model.StateEnded {
		t.Fatal("ended")
	}
}

func TestApplyClearReplacesSession(t *testing.T) {
	rec := &model.PaneRecord{}
	apply(rec, t, "SessionStart", "UserPromptSubmit")
	rec.Claude.PID, rec.Claude.Args, rec.Claude.PermissionMode = 42, []string{"claude", "--model", "x"}, "acceptEdits"
	old := rec.Claude.SessionID
	firstStart := rec.Claude.StartedAt
	apply(rec, t, "SessionEnd.clear")
	if rec.Claude.SessionID != old || rec.Activity.State == model.StateEnded {
		t.Fatal("clear must not end the session record")
	}
	apply(rec, t, "SessionStart.clear")
	c := rec.Claude
	if c.SessionID == old || c.SessionID != "25a38bb4-e4e7-4456-87c6-d6778c7f2053" || !strings.Contains(c.TranscriptPath, c.SessionID) {
		t.Fatalf("new session not adopted: %+v", c)
	}
	if c.PID != 42 || c.PermissionMode != "acceptEdits" || len(c.Args) != 3 || c.Source != "clear" {
		t.Fatalf("process facts lost on /clear: %+v", c)
	}
	if rec.Activity.State != model.StateIdle || rec.Activity.PromptExcerpt != "" {
		t.Fatalf("activity carried over: %+v", rec.Activity)
	}
	if !c.StartedAt.After(firstStart) && !c.StartedAt.Equal(firstStart) {
		t.Fatal("started at")
	}
}

func TestApplyResumeRefreshesStartedAt(t *testing.T) {
	// After a restore, `claude --resume <id>` is a NEW process that fires SessionStart with the
	// SAME session id. StartedAt must move forward, or the pid-reuse guard (process started
	// <= StartedAt+1m) marks the live resumed claude as dead and it gets resumed twice.
	rec := &model.PaneRecord{}
	t1 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	Apply(rec, ev("SessionStart", "S", func(e *model.AgentEvent) { e.Source = "startup"; e.Time = t1 }))
	t2 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	Apply(rec, ev("SessionStart", "S", func(e *model.AgentEvent) { e.Source = "resume"; e.Time = t2 }))
	if !rec.Claude.StartedAt.Equal(t2) {
		t.Fatalf("StartedAt %v, want %v", rec.Claude.StartedAt, t2)
	}
	if rec.Claude.Source != "resume" {
		t.Fatal("source")
	}
}

func TestApplyRealParallelFixtures(t *testing.T) {
	// The captured payloads come from different runs; replay them as one session.
	forceSession = "one-session"
	defer func() { forceSession = "" }()
	rec := &model.PaneRecord{}
	apply(rec, t, "SessionStart.headless", "PreToolUse.agent", "PreToolUse.in-subagent", "PreToolUse")
	a := rec.Activity
	if len(a.InFlightSubagents) != 1 || len(a.InFlightTools) != 2 {
		t.Fatalf("tools %v subagents %v", a.InFlightTools, a.InFlightSubagents)
	}
	apply(rec, t, "PostToolUse.agent")
	if len(a.InFlightSubagents) != 0 {
		t.Fatal("Agent PostToolUse did not clear subagent")
	}
	// events without a session id don't create a record
	r2 := &model.PaneRecord{}
	Apply(r2, model.AgentEvent{Event: "Stop"})
	if r2.Claude != nil || r2.UpdatedAt.IsZero() {
		t.Fatalf("%+v", r2)
	}
	// missing activity is recreated
	r3 := &model.PaneRecord{Claude: &model.ClaudeSession{SessionID: "S"}}
	Apply(r3, model.AgentEvent{Event: "Stop", SessionID: "S"})
	if r3.Activity == nil || r3.Activity.State != model.StateIdle {
		t.Fatalf("%+v", r3.Activity)
	}
}

func TestNormalizeArgv(t *testing.T) {
	cases := []struct{ in, want []string }{
		{nil, []string{"claude"}},
		{[]string{"claude"}, []string{"claude"}},
		{[]string{"/opt/homebrew/bin/claude", "--resume", "abc", "--model", "opus", "fix the bug"},
			[]string{"claude", "--model", "opus"}},
		{[]string{"node", "/x/cli.js", "-c", "--dangerously-skip-permissions", "-r", "id", "--session-id", "u"},
			[]string{"claude", "--dangerously-skip-permissions"}},
		{[]string{"claude", "--resume=abc", "--continue", "--fork-session", "--model=sonnet"}, []string{"claude", "--model=sonnet"}},
		{[]string{"claude", "-w", "feat", "--worktree", "x", "--permission-mode", "plan", "--effort", "high"},
			[]string{"claude", "--effort", "high"}},
		{[]string{"claude", "--add-dir", "/a", "/b", "--allowedTools", "Bash(git:*)", "Edit", "--verbose", "prompt"},
			[]string{"claude", "--add-dir", "/a", "/b", "--allowedTools", "Bash(git:*)", "Edit", "--verbose"}},
		{[]string{"claude", "--mcp-config", "a.json", "b.json", "--", "the prompt", "--model", "x"},
			[]string{"claude", "--mcp-config", "a.json", "b.json"}},
		{[]string{"claude", "-p", "summarize", "--output-format", "json", "-"}, []string{"claude", "-p", "--output-format", "json"}},
		{[]string{"claude", "--settings", `{"a":1}`, "--setting-sources", "project"},
			[]string{"claude", "--settings", `{"a":1}`, "--setting-sources", "project"}},
		{[]string{"claude", "--resume", "--model", "x"}, []string{"claude", "--model", "x"}}, // picker form
		{[]string{"bun", "/x/claude", "--tmux", "--bg", "--cloud", "c"}, []string{"claude"}},
	}
	for _, tc := range cases {
		if got := NormalizeArgv(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
	if !IsHeadless([]string{"claude", "--print"}) || IsHeadless([]string{"claude", "--model", "p"}) {
		t.Fatal("IsHeadless")
	}
	if PermissionModeOf([]string{"claude", "--permission-mode", "plan"}) != "plan" ||
		PermissionModeOf([]string{"claude", "--permission-mode=auto"}) != "auto" ||
		PermissionModeOf([]string{"claude", "--", "--permission-mode", "x"}) != "" || PermissionModeOf([]string{"claude", "--permission-mode"}) != "" {
		t.Fatal("PermissionModeOf")
	}
}

func TestResumeCommand(t *testing.T) {
	s := model.ClaudeSession{SessionID: "S", Args: []string{"claude", "--model", "opus"}, PermissionMode: "acceptEdits"}
	got := Adapter{}.ResumeCommand(s, "")
	if strings.Join(got, " ") != "claude --resume S --model opus --permission-mode acceptEdits" {
		t.Fatalf("%q", got)
	}
	got = Adapter{}.ResumeCommand(s, "brief \"x\"")
	if got[len(got)-2] != "--" || got[len(got)-1] != "brief \"x\"" {
		t.Fatalf("%q", got)
	}
	// default (manual) mode → --permission-mode manual; bypass with --dangerously-skip-permissions: no flag
	s2 := model.ClaudeSession{SessionID: "S", Args: []string{"claude", "--dangerously-skip-permissions"}, PermissionMode: "bypassPermissions"}
	if j := strings.Join(Adapter{}.ResumeCommand(s2, ""), " "); j != "claude --resume S --dangerously-skip-permissions" {
		t.Fatalf("%q", j)
	}
	s2.Args, s2.PermissionMode = []string{"claude"}, "default"
	if j := strings.Join(Adapter{}.ResumeCommand(s2, ""), " "); j != "claude --resume S --permission-mode manual" {
		t.Fatalf("%q", j)
	}
	s2.PermissionMode = "bypassPermissions"
	if j := strings.Join(Adapter{}.ResumeCommand(s2, ""), " "); j != "claude --resume S --permission-mode bypassPermissions" {
		t.Fatalf("%q", j)
	}
	// /model switch adds --model unless already given
	s3 := model.ClaudeSession{SessionID: "S", Args: []string{"claude"}, Model: "sonnet", ModelSwitched: true}
	if j := strings.Join(Adapter{}.ResumeCommand(s3, ""), " "); j != "claude --resume S --model sonnet" {
		t.Fatalf("%q", j)
	}
	s3.Args = []string{"claude", "--model=opus"}
	if j := strings.Join(Adapter{}.ResumeCommand(s3, ""), " "); j != "claude --resume S --model=opus" {
		t.Fatalf("%q", j)
	}
	// stale args can never smuggle session-selection flags into the resume command
	s4 := model.ClaudeSession{SessionID: "S", Args: []string{"claude", "--continue", "-c", "--resume", "OTHER", "--session-id", "X", "--fork-session", "--verbose"}}
	got = Adapter{}.ResumeCommand(s4, "b")
	for _, bad := range []string{"--continue", "-c", "OTHER", "--session-id", "--fork-session"} {
		for _, a := range got {
			if a == bad {
				t.Fatalf("resume command contains %q: %q", bad, got)
			}
		}
	}
	if strings.Join(got, " ") != "claude --resume S --verbose -- b" {
		t.Fatalf("%q", got)
	}
	if j := strings.Join(Adapter{}.ResumeCommand(model.ClaudeSession{SessionID: "S"}, ""), " "); j != "claude --resume S" {
		t.Fatalf("%q", j)
	}
}

func FuzzParseHook(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(hooksDir, "*.json"))
	for _, p := range files {
		b, _ := os.ReadFile(p)
		f.Add(strings.SplitN(filepath.Base(p), ".", 2)[0], b)
	}
	f.Add("PreToolUse", []byte(`{"tool_input":[1]}`))
	f.Add("SubagentStop", []byte(`{"agent_type":null}`))
	f.Fuzz(func(t *testing.T, event string, raw []byte) {
		ev, err := Adapter{}.ParseHook(event, raw, nil)
		if err != nil {
			return
		}
		rec := &model.PaneRecord{}
		Apply(rec, ev)
		Apply(rec, ev)
		if len([]rune(ev.Prompt)) > 501 || len([]rune(ev.Message)) > 201 {
			t.Fatal("excerpt too long")
		}
	})
}

func FuzzResumeCommandNeverContinues(f *testing.F) {
	f.Add("--continue -c --model x prompt")
	f.Add("--resume=abc -r x --session-id y --fork-session")
	f.Fuzz(func(t *testing.T, line string) {
		args := append([]string{"claude"}, strings.Fields(line)...)
		got := Adapter{}.ResumeCommand(model.ClaudeSession{SessionID: "S", Args: NormalizeArgv(args)}, "")
		for i, a := range got {
			if a == "--" {
				break
			}
			if a == "--continue" || a == "-c" || (i > 2 && (a == "--resume" || a == "-r" || strings.HasPrefix(a, "--resume="))) {
				t.Fatalf("%q", got)
			}
		}
	})
}
