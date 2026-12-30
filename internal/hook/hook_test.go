package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

const paneU = "0f6b0c1e-1111-4222-8333-944444444444"

func layout(dir string) fs.Layout { return fs.Layout{ConfigDir: dir, StateDir: dir} }

func deps(dir string, env map[string]string) Deps {
	return Deps{
		Layout: layout(dir),
		Getenv: func(k string) string { return env[k] },
		Argv: func(pid int) ([]string, error) {
			if pid == 4242 {
				return []string{"/opt/homebrew/bin/claude", "--model", "opus", "--permission-mode", "plan", "--resume", "x", "hello"}, nil
			}
			return nil, fmt.Errorf("no such process")
		},
		Clone: func(src, dst string) error {
			b, err := os.ReadFile(src)
			if err != nil {
				return err
			}
			return os.WriteFile(dst, b, 0o600)
		},
		Now:      time.Now,
		MaxFileB: 1 << 20,
	}
}

func baseEnv() map[string]string {
	return map[string]string{"LAZARUS_PANE_UUID": paneU, "CLAUDE_PID": "4242", "TMUX": "/private/tmp/tmux-501/default,123,0", "TMUX_PANE": "%7"}
}

func readPane(t *testing.T, dir string) *model.PaneRecord {
	t.Helper()
	b, err := os.ReadFile(layout(dir).PaneFile(paneU))
	if err != nil {
		t.Fatal(err)
	}
	r, err := model.DecodePane(b)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func payload(event, sid string, extra map[string]any) []byte {
	m := map[string]any{"session_id": sid, "cwd": "/w", "hook_event_name": event, "transcript_path": "/t/" + sid + ".jsonl"}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func TestClaudeHookRecordsSession(t *testing.T) {
	dir := t.TempDir()
	d := deps(dir, baseEnv())
	if err := Claude("SessionStart", bytes.NewReader(payload("SessionStart", "S1", map[string]any{"source": "startup"})), d); err != nil {
		t.Fatal(err)
	}
	r := readPane(t, dir)
	c := r.Claude
	if c.SessionID != "S1" || c.PID != 4242 || strings.Join(c.Args, " ") != "claude --model opus" || c.Headless {
		t.Fatalf("%+v", c)
	}
	if c.PermissionMode != "plan" {
		t.Fatalf("permission mode from argv lost: %q", c.PermissionMode)
	}
	if r.Location.TmuxSocket != "/private/tmp/tmux-501/default" || r.Location.TmuxPane != "%7" || r.PaneUUID != paneU || r.SchemaVersion != model.SchemaVersion {
		t.Fatalf("%+v", r)
	}
	if st, _ := os.Stat(layout(dir).PaneFile(paneU)); st.Mode().Perm() != fs.FilePerm {
		t.Fatalf("perm %v", st.Mode())
	}
	// a hook-reported mode wins over the argv one
	_ = Claude("UserPromptSubmit", bytes.NewReader(payload("UserPromptSubmit", "S1", map[string]any{"prompt": "go", "permission_mode": "acceptEdits"})), d)
	if r := readPane(t, dir); r.Claude.PermissionMode != "acceptEdits" || r.Activity.State != model.StateWorking {
		t.Fatalf("%+v", r.Claude)
	}
}

func TestClaudeHookResumeByNewProcessMovesStartedAt(t *testing.T) {
	dir := t.TempDir()
	env := baseEnv()
	d := deps(dir, env)
	t1 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	d.Now = func() time.Time { return t1 }
	_ = Claude("SessionStart", bytes.NewReader(payload("SessionStart", "S1", nil)), d)
	// after a restore a new claude process (new pid) resumes the same session
	env["CLAUDE_PID"] = "5555"
	t2 := t1.Add(26 * time.Hour)
	d.Now = func() time.Time { return t2 }
	d.Argv = func(pid int) ([]string, error) { return []string{"claude", "--resume", "S1", "--model", "opus"}, nil }
	_ = Claude("SessionStart", bytes.NewReader(payload("SessionStart", "S1", map[string]any{"source": "resume"})), d)
	r := readPane(t, dir)
	if r.Claude.PID != 5555 || !r.Claude.StartedAt.Equal(t2) || strings.Join(r.Claude.Args, " ") != "claude --model opus" {
		t.Fatalf("%+v", r.Claude)
	}
}

func TestClaudeHookParallelGoroutines(t *testing.T) {
	dir := t.TempDir()
	d := deps(dir, baseEnv())
	_ = Claude("UserPromptSubmit", bytes.NewReader(payload("UserPromptSubmit", "S1", map[string]any{"prompt": "x"})), d)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := payload("PreToolUse", "S1", map[string]any{"tool_name": "Bash", "tool_use_id": fmt.Sprintf("toolu_%d", i),
				"tool_input": map[string]any{"command": fmt.Sprintf("sleep %d", i)}})
			if err := Claude("PreToolUse", bytes.NewReader(p), d); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	r := readPane(t, dir)
	if len(r.Activity.InFlightTools) != 3 {
		t.Fatalf("lost parallel tools: %v", r.Activity.InFlightTools)
	}
}

// TestHelperHook is run as a child process by TestClaudeHookParallelProcesses.
func TestHelperHook(t *testing.T) {
	dir := os.Getenv("LZ_HOOK_HELPER_DIR")
	if dir == "" {
		t.Skip("helper")
	}
	d := deps(dir, baseEnv())
	if err := Claude("PreToolUse", os.Stdin, d); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
}

func TestClaudeHookParallelProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	dir := t.TempDir()
	d := deps(dir, baseEnv())
	_ = Claude("UserPromptSubmit", bytes.NewReader(payload("UserPromptSubmit", "S1", map[string]any{"prompt": "x"})), d)
	const n = 3
	for round := 0; round < 3; round++ {
		var cmds []*exec.Cmd
		for i := 0; i < n; i++ {
			c := exec.Command(os.Args[0], "-test.run=^TestHelperHook$", "-test.count=1")
			c.Env = append(os.Environ(), "LZ_HOOK_HELPER_DIR="+dir)
			c.Stdin = bytes.NewReader(payload("PreToolUse", "S1", map[string]any{"tool_name": "Read",
				"tool_use_id": fmt.Sprintf("toolu_r%d_%d", round, i), "tool_input": map[string]any{"file_path": "/w/f"}}))
			var errb bytes.Buffer
			c.Stderr = &errb
			cmds = append(cmds, c)
		}
		for _, c := range cmds {
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range cmds {
			if err := c.Wait(); err != nil {
				t.Fatalf("helper: %v %s", err, c.Stderr)
			}
		}
	}
	r := readPane(t, dir)
	if len(r.Activity.InFlightTools) != 3*n {
		t.Fatalf("expected %d in-flight tools, got %d: %v", 3*n, len(r.Activity.InFlightTools), r.Activity.InFlightTools)
	}
}

func TestClaudeHookJournal(t *testing.T) {
	dir := t.TempDir()
	work := t.TempDir()
	f := filepath.Join(work, "main.go")
	_ = os.WriteFile(f, []byte("v0"), 0o600)
	d := deps(dir, baseEnv())
	step := 0
	d.Now = func() time.Time { step++; return time.Unix(int64(1000+step), 0) }
	pre := func(sid string) {
		_ = Claude("PreToolUse", bytes.NewReader(payload("PreToolUse", sid, map[string]any{"tool_name": "Edit", "tool_use_id": "t" + fmt.Sprint(step),
			"tool_input": map[string]any{"file_path": f}})), d)
	}
	post := func(sid string) {
		_ = Claude("PostToolUse", bytes.NewReader(payload("PostToolUse", sid, map[string]any{"tool_name": "Edit", "tool_use_id": "t",
			"tool_input": map[string]any{"file_path": f}})), d)
	}
	pre("S1")
	_ = os.WriteFile(f, []byte("v1"), 0o600)
	post("S1")
	pre("S1")
	_ = os.WriteFile(f, []byte("v2"), 0o600)
	post("S1")
	pre("S2")
	// relative paths and non-file tools are not journaled
	_ = Claude("PreToolUse", bytes.NewReader(payload("PreToolUse", "S2", map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": "rel.go"}})), d)
	_ = Claude("PreToolUse", bytes.NewReader(payload("PreToolUse", "S2", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": f}})), d)
	j := fs.Journal{Dir: layout(dir).JournalDir()}
	es, _ := j.Entries()
	var got []string
	for _, e := range es[f] {
		b, _ := os.ReadFile(j.BlobPath(e))
		got = append(got, e.Kind+":"+e.Session+":"+string(b))
	}
	if strings.Join(got, ",") != "original:S1:v0,good:S1:v1,good:S1:v2,original:S2:v2" || len(es) != 1 {
		t.Fatalf("journal %v (%d paths)", got, len(es))
	}
}

func TestClaudeHookPausedAndErrors(t *testing.T) {
	dir := t.TempDir()
	d := deps(dir, baseEnv())
	_ = os.WriteFile(layout(dir).PausedFile(), nil, 0o600)
	if err := Claude("SessionStart", bytes.NewReader(payload("SessionStart", "S1", nil)), d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(layout(dir).PaneFile(paneU)); !os.IsNotExist(err) {
		t.Fatal("paused hook wrote a pane file")
	}
	_ = os.Remove(layout(dir).PausedFile())
	if err := Claude("Stop", strings.NewReader("{bad"), d); err == nil {
		t.Fatal("bad payload")
	}
	d2 := deps(dir, map[string]string{})
	if err := Claude("Stop", bytes.NewReader(payload("Stop", "S", nil)), d2); err == nil {
		t.Fatal("no pane identity should error")
	}
	// a corrupt pane file is replaced, not fatal
	_ = os.MkdirAll(layout(dir).PanesDir(), 0o700)
	_ = os.WriteFile(layout(dir).PaneFile(paneU), []byte("{corrupt"), 0o600)
	env := baseEnv()
	env["CLAUDE_PID"] = "" // falls back to the parent pid; Argv fails → no args recorded
	if err := Claude("Stop", bytes.NewReader(payload("Stop", "S9", nil)), deps(dir, env)); err != nil {
		t.Fatal(err)
	}
	if r := readPane(t, dir); r.Claude.SessionID != "S9" || r.Claude.PID != 0 {
		t.Fatalf("%+v", r.Claude)
	}
	// the lock is held by someone else for longer than the timeout
	lk, err := fs.LockFile(layout(dir).PaneFile(paneU)+".lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lk.Unlock() }()
	start := time.Now()
	if err := Claude("Stop", bytes.NewReader(payload("Stop", "S9", nil)), d); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("locked: %v", err)
	}
}

func TestPaneUUID(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if PaneUUID(get(map[string]string{"LAZARUS_PANE_UUID": paneU})) != paneU {
		t.Fatal("env uuid")
	}
	// invalid ids (path traversal, too short/long) are not trusted
	for _, bad := range []string{"../../etc/x", "short", strings.Repeat("a", 65), "abc/defghij", "abc defghij"} {
		if u := PaneUUID(get(map[string]string{"LAZARUS_PANE_UUID": bad})); u != "" {
			t.Errorf("%q accepted as %q", bad, u)
		}
	}
	tm := PaneUUID(get(map[string]string{"TMUX": "/tmp/tmux-501/default,1,0", "TMUX_PANE": "%3"}))
	tm2 := PaneUUID(get(map[string]string{"TMUX": "/tmp/tmux-501/default,1,0", "TMUX_PANE": "%4"}))
	it := PaneUUID(get(map[string]string{"ITERM_SESSION_ID": "w0t0p0:ABC"}))
	ki := PaneUUID(get(map[string]string{"KITTY_WINDOW_ID": "3", "KITTY_LISTEN_ON": "unix:/x"}))
	we := PaneUUID(get(map[string]string{"WEZTERM_PANE": "2"}))
	// tmux pane wins over the terminal session it runs in
	both := PaneUUID(get(map[string]string{"TMUX": "/tmp/tmux-501/default,1,0", "TMUX_PANE": "%3", "ITERM_SESSION_ID": "w0t0p0:ABC"}))
	seen := map[string]bool{}
	for _, u := range []string{tm, tm2, it, ki, we} {
		if !strings.HasPrefix(u, "loc-") || len(u) != 40 || !validUUID(u) || seen[u] {
			t.Errorf("derived %q", u)
		}
		seen[u] = true
	}
	if both != tm {
		t.Error("tmux location must win")
	}
	if PaneUUID(get(map[string]string{"TMUX": "/tmp/tmux-501/default,1,0", "TMUX_PANE": "%3"})) != tm {
		t.Error("not stable")
	}
	if PaneUUID(get(map[string]string{})) != "" {
		t.Error("no location → no uuid")
	}
	if socketOf("/tmp/s,1,2") != "/tmp/s" || socketOf("/tmp/s") != "/tmp/s" {
		t.Error("socketOf")
	}
}

func TestNotifyTmux(t *testing.T) {
	dir := t.TempDir()
	l := layout(dir)
	if err := NotifyTmux(l, "/tmp/tmux-501/default"); err != nil {
		t.Fatal(err)
	}
	if err := NotifyTmux(l, "/tmp/tmux-501/default"); err != nil { // already dirty: no-op
		t.Fatal(err)
	}
	_ = NotifyTmux(l, "/tmp/tmux-501/other")
	ents, _ := os.ReadDir(l.DirtyDir())
	if len(ents) != 2 {
		t.Fatalf("%v", ents)
	}
	b, _ := os.ReadFile(filepath.Join(l.DirtyDir(), ents[0].Name()))
	if !strings.HasPrefix(string(b), "/tmp/tmux-501/") {
		t.Fatalf("%q", b)
	}
	if err := NotifyTmux(fs.Layout{StateDir: "/dev/null/x"}, "s"); err == nil {
		t.Fatal("unwritable dir")
	}
}

func BenchmarkClaudeHook(b *testing.B) {
	dir := b.TempDir()
	d := deps(dir, baseEnv())
	p := payload("PreToolUse", "S1", map[string]any{"tool_name": "Bash", "tool_use_id": "t", "tool_input": map[string]any{"command": "ls"}})
	for i := 0; i < b.N; i++ {
		_ = Claude("PreToolUse", bytes.NewReader(p), d)
	}
}

func TestNestedClaudeIgnored(t *testing.T) {
	dir := t.TempDir()
	parents := map[int]int{300: 200, 200: 100} // 300 (claude -p) ← 200 (bash) ← 100 (pane claude)
	env := map[string]string{"LAZARUS_PANE_UUID": "11111111-2222-4333-8444-555555555555", "CLAUDE_PID": "100"}
	d := Deps{Layout: fs.Layout{ConfigDir: dir, StateDir: dir}, Getenv: func(k string) string { return env[k] },
		Argv: func(int) ([]string, error) { return []string{"claude"}, nil }, Clone: func(string, string) error { return nil },
		Now: time.Now, Parent: func(p int) (int, error) { return parents[p], nil }, Alive: func(int) bool { return true }}
	if err := Claude("SessionStart", strings.NewReader(`{"session_id":"parent-session","cwd":"/x"}`), d); err != nil {
		t.Fatal(err)
	}
	env["CLAUDE_PID"] = "300"
	if err := Claude("SessionStart", strings.NewReader(`{"session_id":"child-session","cwd":"/x"}`), d); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(d.Layout.PaneFile(env["LAZARUS_PANE_UUID"]))
	if !strings.Contains(string(b), "parent-session") || strings.Contains(string(b), "child-session") {
		t.Fatalf("nested claude took over the pane: %s", b)
	}
}

// A tmux server started from a Lazarus pane hands that pane's identity to every pane it
// creates. A claude run directly as a tmux pane's command must not write into that pane.
func TestInheritedPaneIdentityIgnored(t *testing.T) {
	dir := t.TempDir()
	tab := "11111111-2222-4333-8444-555555555555"
	parents := map[int]int{500: 400, 400: 1, 210: 200} // 500 claude ← 400 tmux pane cmd; 210 claude ← 200 tab shell
	env := map[string]string{"LAZARUS_PANE_UUID": tab, "LAZARUS_PANE_PID": "200", "CLAUDE_PID": "500",
		"TMUX": "/private/tmp/tmux-501/default,123,0", "TMUX_PANE": "%3"}
	d := Deps{Layout: fs.Layout{ConfigDir: dir, StateDir: dir}, Getenv: func(k string) string { return env[k] },
		Argv: func(int) ([]string, error) { return []string{"claude"}, nil }, Clone: func(string, string) error { return nil },
		Now: time.Now, Parent: func(p int) (int, error) { return parents[p], nil }, Alive: func(int) bool { return true }}
	if err := Claude("SessionStart", strings.NewReader(`{"session_id":"tmux-session","cwd":"/x"}`), d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.Layout.PaneFile(tab)); err == nil {
		t.Fatal("claude in a tmux pane wrote into the tab that started the tmux server")
	}
	b, err := os.ReadFile(d.Layout.PaneFile(locationUUID(d.Getenv)))
	if err != nil || !strings.Contains(string(b), "tmux-session") {
		t.Fatalf("tmux pane record: %s %v", b, err)
	}
	// the tab's own claude (child of the tab shell) still uses the tab identity
	env["CLAUDE_PID"], env["TMUX"], env["TMUX_PANE"] = "210", "", ""
	if err := Claude("SessionStart", strings.NewReader(`{"session_id":"tab-session","cwd":"/x"}`), d); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(d.Layout.PaneFile(tab)); !strings.Contains(string(b), "tab-session") {
		t.Fatalf("tab record: %s", b)
	}
}
