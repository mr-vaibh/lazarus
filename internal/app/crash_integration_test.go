//go:build integration

package app

// Crash scenario (spec §19 tests 1, 3, 4, 5, 7, 8, 10, 12, 13, 14, 15, 16, 18 at tmux level).
// Real tmux on a private socket, real zsh with the Lazarus snippet, a fake `claude` that emits real
// hook events, LAZARUS_HOME in a temp dir. Never touches the owner's tmux, terminal or Claude.
//
//	make build && LAZARUS_TEST_TMUX=1 go test -tags integration -run TestCrashScenario -v ./internal/app/

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type scen struct {
	t     *testing.T
	dir   string
	home  string
	sock  string
	bin   string
	env   []string
	calls string
}

const plantedSecret = "sk-ant-PLANTEDsecret0123456789abcdefXYZ"

func newScen(t *testing.T) *scen {
	if os.Getenv("LAZARUS_TEST_TMUX") != "1" {
		t.Skip("set LAZARUS_TEST_TMUX=1")
	}
	bin, _ := filepath.Abs("../../bin/lazarus")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("run make build first")
	}
	dir, err := os.MkdirTemp("/tmp", "lzacc-")
	if err != nil {
		t.Fatal(err)
	}
	s := &scen{t: t, dir: dir, home: filepath.Join(dir, "home"), sock: filepath.Join(dir, "tmux.sock"), bin: bin,
		calls: filepath.Join(dir, "claude-calls.log")}
	fakebin := filepath.Join(s.home, "fakebin")
	must(t, os.MkdirAll(fakebin, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte(
		"terminal = \"none\"\nauto_continue_grace_s = 2\nnetwork_wait_s = 1\nclaude_launch_gap_s = 0.3\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(s.home, ".zshrc"), []byte("path=("+fakebin+" $path)\nunsetopt BEEP\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(s.home, ".tmux.conf"), nil, 0o600))
	// Ubuntu's /etc/zsh/zshrc runs compinit, which can stop at an "insecure directories" prompt.
	must(t, os.WriteFile(filepath.Join(s.home, ".zshenv"), []byte("skip_global_compinit=1\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(fakebin, "claude"), []byte(fakeClaude(bin, dir)), 0o700))
	must(t, os.WriteFile(filepath.Join(fakebin, "git"), []byte("#!/bin/sh\necho \"fake git $*\" >> "+dir+"/git-calls.log\nsleep 100000 #"+filepath.Base(dir)+"\ntrue\n"), 0o700))
	s.env = []string{"HOME=" + os.Getenv("HOME"), "USER=" + os.Getenv("USER"), "LAZARUS_HOME=" + dir, "ZDOTDIR=" + s.home,
		"PATH=" + fakebin + ":/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin", "SHELL=" + zshPath(), "TERM=xterm-256color",
		"LAZARUS_TMUX_SOCKETS=" + s.sock, "LANG=en_US.UTF-8"}
	out := s.lz("install", "--user-home", s.home, "--no-service", "--no-doctor")
	t.Log(out)
	t.Cleanup(func() {
		_ = exec.Command("tmux", "-S", s.sock, "kill-server").Run()
		_ = exec.Command("pkill", "-f", "sleep 100000 #"+filepath.Base(dir)).Run()
		s.lz("uninstall", "--purge", "--no-service")
		if !t.Failed() {
			_ = os.RemoveAll(dir)
		} else {
			t.Logf("left %s for inspection", dir)
		}
	})
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fakeClaude emits hook events like Claude Code, logs its argv, then sleeps (tagged for cleanup).
func fakeClaude(bin, dir string) string {
	return `#!/usr/bin/env zsh
print -r -- "$PWD :: $*" >> ` + dir + `/claude-calls.log
B=` + bin + `
sid=${FAKE_SID:-aaaaaaaa-0000-4000-8000-$(printf %012d $$)}
headless=
for ((i=1; i<=$#; i++)); do [[ ${@[i]} == --resume ]] && sid=${@[i+1]}; [[ ${@[i]} == -p ]] && headless=1; done
tp=` + dir + `/transcripts/$sid.jsonl; mkdir -p ${tp:h}; [[ -e $tp ]] || touch $tp
h() { CLAUDE_PID=$$ $B hook claude $1 <<<"$2"; }
h SessionStart "{\"session_id\":\"$sid\",\"transcript_path\":\"$tp\",\"cwd\":\"$PWD\",\"source\":\"startup\"}"
if [[ -n $FAKE_WORK ]]; then
  h UserPromptSubmit "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"prompt\":\"refactor the parser, key ` + plantedSecret + `\",\"permission_mode\":\"acceptEdits\"}"
  print -r -- "original content" > $PWD/journaled.txt
  h PreToolUse "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"tool_name\":\"Write\",\"tool_use_id\":\"w0\",\"tool_input\":{\"file_path\":\"$PWD/journaled.txt\"}}"
  print -r -- "good content written by the agent" > $PWD/journaled.txt
  h PostToolUse "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"tool_name\":\"Write\",\"tool_use_id\":\"w0\",\"tool_input\":{\"file_path\":\"$PWD/journaled.txt\"}}"
  h PreToolUse "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"tool_name\":\"Bash\",\"tool_use_id\":\"t1\",\"tool_input\":{\"command\":\"npm test\"}}" &
  h PreToolUse "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"tool_name\":\"Edit\",\"tool_use_id\":\"t2\",\"tool_input\":{\"file_path\":\"$PWD/a.go\"}}" &
  h PreToolUse "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"tool_name\":\"Agent\",\"tool_use_id\":\"t3\",\"tool_input\":{\"description\":\"explore code\"}}" &
  wait
  # like Claude's Bash tool with run_in_background: a shell -c that stays the parent
  /bin/zsh -c 'eval "sleep 100000 #devserver" && pwd >/dev/null' &
fi
[[ -n $FAKE_WAIT ]] && h Notification "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"notification_type\":\"permission_prompt\",\"message\":\"Claude needs your permission\"}"
[[ -n $headless ]] && h UserPromptSubmit "{\"session_id\":\"$sid\",\"cwd\":\"$PWD\",\"prompt\":\"loop step\",\"permission_mode\":\"default\"}"
exec sleep 100000 #` + filepath.Base(dir) + `
`
}

func (s *scen) lz(args ...string) string {
	cmd := exec.Command(s.bin, args...)
	cmd.Env = s.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Logf("lazarus %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (s *scen) tm(args ...string) string {
	cmd := exec.Command("tmux", append([]string{"-S", s.sock}, args...)...)
	cmd.Env = s.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Logf("tmux %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// waitReady waits until the pane's shell has drawn its first prompt (its state file exists),
// because zsh discards typeahead that arrives before its line editor starts (seen on Linux).
func (s *scen) waitReady(target string) {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if s.uuidOf(target) != "" {
			time.Sleep(300 * time.Millisecond)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.t.Logf("pane %s never became ready; screen:\n%s", target, s.tm("capture-pane", "-p", "-t", target))
}

func (s *scen) keys(target, text string) {
	s.waitReady(target)
	s.tm("send-keys", "-t", target, "-l", text)
	s.tm("send-keys", "-t", target, "Enter")
}

func (s *scen) waitFile(p, want string, d time.Duration) string {
	deadline := time.Now().Add(d)
	for {
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), want) || time.Now().After(deadline) {
			return string(b)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// probe runs a command in a pane and returns what it wrote.
func (s *scen) probe(target, shellExpr string) string {
	f := filepath.Join(s.dir, fmt.Sprintf("probe-%d", time.Now().UnixNano()))
	s.keys(target, "print -r -- "+shellExpr+" > "+f+"; print -r -- __done >> "+f)
	out := s.waitFile(f, "__done", 5*time.Second)
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(out), "__done"))
}

func (s *scen) uuidOf(target string) string {
	tty := s.tm("display", "-p", "-t", target, "#{pane_tty}")
	ents, _ := os.ReadDir(filepath.Join(s.dir, "state", "shell"))
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(s.dir, "state", "shell", e.Name()))
		if strings.Contains(string(b), "tty $'"+tty+"'") && !strings.Contains(string(b), "\nclosed") {
			return strings.TrimSuffix(e.Name(), ".env")
		}
	}
	return ""
}

func (s *scen) crash() {
	pid := s.tm("display", "-p", "#{pid}")
	_ = exec.Command("kill", "-9", pid).Run()
	time.Sleep(500 * time.Millisecond)
	_ = exec.Command("pkill", "-9", "-f", "sleep 100000 #").Run() // only our tagged fakes/dev servers
	time.Sleep(300 * time.Millisecond)
}

func (s *scen) callsSince(n int) []string {
	b, _ := os.ReadFile(s.calls)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if n > len(lines) {
		return nil
	}
	return lines[n:]
}

func (s *scen) callCount() int { return len(s.callsSince(0)) }

func TestCrashScenario(t *testing.T) {
	s := newScen(t)
	work := filepath.Join(s.dir, "repo")
	must(t, os.MkdirAll(filepath.Join(work, ".git"), 0o700))
	venv := filepath.Join(s.dir, "venv")
	must(t, os.MkdirAll(filepath.Join(venv, "bin"), 0o700))
	must(t, os.WriteFile(filepath.Join(venv, "bin", "activate"), []byte("export VIRTUAL_ENV="+venv+"\nexport PATH="+venv+"/bin:$PATH\n"), 0o600))
	gone := filepath.Join(s.dir, "gone-repo")
	must(t, os.MkdirAll(gone, 0o700))

	// ---- build the scenario ----
	cmd := exec.Command("tmux", "-S", s.sock, "-f", filepath.Join(s.home, ".tmux.conf"), "new-session", "-d", "-s", "alpha",
		"-n", "editor", "-x", "220", "-y", "60", "-c", work)
	cmd.Env = s.env
	must(t, cmd.Run())
	time.Sleep(700 * time.Millisecond)
	s.tm("new-window", "-d", "-t", "alpha:2", "-c", work)
	s.tm("split-window", "-d", "-t", "alpha:2.0", "-c", work)
	s.tm("split-window", "-h", "-d", "-t", "alpha:2.0", "-c", gone)
	s.tm("new-session", "-d", "-s", "beta", "-c", s.dir)
	for i := 1; i <= 3; i++ {
		s.tm("new-window", "-d", "-t", fmt.Sprintf("beta:%d", i), "-c", s.dir)
	}
	s.tm("new-session", "-d", "-s", "alpha-view", "-t", "alpha")
	s.tm("set-buffer", "-b", "buf1", "first buffer")
	s.tm("set-buffer", "-b", "buf2", "second buffer")
	s.tm("set-buffer", "-b", "buf3", "token "+plantedSecret)
	time.Sleep(time.Second)

	a := "alpha:0.0"
	s.keys(a, "source "+venv+"/bin/activate; export FOO='bar baz'; alias gs='git status'; export MY_API_TOKEN="+plantedSecret)
	s.keys(a, "echo hist-A-1; cd "+work)
	s.keys("alpha:2.0", "FAKE_WORK=1 FAKE_SID=bbbbbbbb-0000-4000-8000-00000000000b claude --model sonnet \"do the thing\"")
	s.keys("alpha:2.1", "FAKE_WAIT=1 FAKE_SID=cccccccc-0000-4000-8000-00000000000c claude")
	s.keys("alpha:2.2", "FAKE_SID=dddddddd-0000-4000-8000-00000000000d claude --model opus --dangerously-skip-permissions")
	s.keys("beta:0", "tail -f /dev/null")
	s.keys("beta:1", "sleep 99999")
	s.keys("beta:2", "git push origin main")
	s.keys("beta:3", "FAKE_SID=eeeeeeee-0000-4000-8000-00000000000e claude -p \"loop step\"")
	time.Sleep(3 * time.Second)
	s.tm("rename-window", "-t", "alpha:0", "editor")
	s.tm("select-pane", "-t", "alpha:2.1", "-T", "reviewer")
	s.tm("set", "-w", "-t", "alpha:2", "synchronize-panes", "on")
	s.tm("resize-pane", "-Z", "-t", "alpha:2.1")

	// /clear in pane D: the session id changes (test 3).
	uD := s.uuidOf("alpha:2.2")
	if uD == "" {
		t.Fatal("pane D has no identity")
	}
	var recD struct {
		Claude struct {
			PID int `json:"pid"`
		} `json:"claude"`
	}
	b, _ := os.ReadFile(filepath.Join(s.dir, "state", "panes", uD+".json"))
	_ = json.Unmarshal(b, &recD)
	hook := func(ev, payload string) {
		c := exec.Command(s.bin, "hook", "claude", ev)
		c.Env = append(append([]string{}, s.env...), "LAZARUS_PANE_UUID="+uD, fmt.Sprintf("CLAUDE_PID=%d", recD.Claude.PID))
		c.Stdin = strings.NewReader(payload)
		must(t, c.Run())
	}
	hook("SessionEnd", `{"session_id":"dddddddd-0000-4000-8000-00000000000d","reason":"clear"}`)
	tpNew := filepath.Join(s.dir, "transcripts", "ffffffff-0000-4000-8000-00000000000f.jsonl")
	must(t, os.WriteFile(tpNew, nil, 0o600))
	hook("SessionStart", `{"session_id":"ffffffff-0000-4000-8000-00000000000f","transcript_path":"`+tpNew+`","cwd":"`+gone+`","source":"clear"}`)

	uA := s.uuidOf(a)
	if uA == "" {
		t.Fatal("pane A has no identity")
	}
	time.Sleep(1500 * time.Millisecond)
	t.Log(s.lz("snapshot"))
	t.Log(s.lz("show"))

	// test 10: the agent's file gets cut off → lazarus files flags it
	must(t, os.WriteFile(filepath.Join(work, "journaled.txt"), []byte("good con"), 0o600))
	files := s.lz("files")
	if !strings.Contains(files, "journaled.txt") || !strings.Contains(files, "cut off") {
		t.Errorf("test 10: lazarus files did not flag the truncated file:\n%s", files)
	}

	// ---- crash 1 ----
	s.crash()
	// test 7: one deleted repo directory
	must(t, os.RemoveAll(gone))
	n0 := s.callCount()
	out := s.lz("restore")
	t.Log(out)
	if !strings.Contains(out, "no longer exists") && !strings.Contains(out, "missing directory") {
		t.Errorf("test 7: no warning about the deleted directory")
	}
	time.Sleep(7 * time.Second)

	// test 1 (tmux part): structure
	wins := s.tm("list-windows", "-a", "-F", "#{session_name}:#{window_index}:#{window_name}:#{window_zoomed_flag}:#{synchronize-panes}:#{automatic-rename}")
	for _, want := range []string{"alpha:0:editor:0:0:0", "alpha:2:", "beta:3:", "alpha-view:2:"} {
		if !strings.Contains(wins, want) {
			t.Errorf("test 1: missing window %q in\n%s", want, wins)
		}
	}
	if !strings.Contains(wins, ":1:1:1") { // alpha:2 zoomed, synchronize-panes on, automatic name
		t.Errorf("test 1: zoom/synchronize-panes/auto-name not restored:\n%s", wins)
	}
	if g := s.tm("display", "-p", "-t", "alpha-view", "#{session_group}"); g != "alpha" {
		t.Errorf("test 1: group = %q", g)
	}
	if att := s.tm("list-sessions", "-F", "#{session_attached}"); strings.Contains(att, "1") {
		t.Errorf("test 1: sessions should come back detached: %s", att)
	}
	bufs := s.tm("list-buffers", "-F", "#{buffer_name}")
	if !strings.Contains(bufs, "buf1") || !strings.Contains(bufs, "buf2") || strings.Contains(bufs, "buf3") {
		t.Errorf("test 1/18: buffers = %q (secret-looking buf3 must be skipped)", bufs)
	}
	if title := s.tm("display", "-p", "-t", "alpha:2.1", "#{pane_title}"); title != "reviewer" {
		t.Errorf("test 1: pane title = %q", title)
	}
	// shell state in pane A
	got := s.probe(a, `"$PWD|$FOO|$VIRTUAL_ENV|$MY_API_TOKEN|${aliases[gs]}|$LAZARUS_PANE_UUID"`)
	want := work + "|bar baz|" + venv + "|" + plantedSecret + "|git status|" + uA
	if rp, _ := filepath.EvalSymlinks(work); rp != work {
		want = strings.Replace(want, work, rp, 1)
	}
	if os.Getenv("LAZARUS_TEST_NO_SECRETS") != "" { // no secret store in this environment
		want = strings.Replace(want, plantedSecret, "", 1)
	}
	if got != want && got != strings.Replace(want, "/private", "", 1) {
		t.Errorf("test 1/12: shell state\n got %q\nwant %q", got, want)
	}
	hist := s.probe(a, `"$(fc -ln 1)"`)
	if !strings.Contains(hist, "echo hist-A-1") {
		t.Errorf("test 1: tab history missing:\n%s", hist)
	}

	// Claude: each pane its own session; flags; briefing; /clear; headless once
	calls := strings.Join(s.callsSince(n0), "\n")
	t.Logf("claude calls after restore:\n%s", calls)
	checks := map[string]string{
		"test 14 working agent continued": "--resume bbbbbbbb-0000-4000-8000-00000000000b --model sonnet --permission-mode acceptEdits -- The machine lost power",
		"test 14 waiting agent continued": "--resume cccccccc-0000-4000-8000-00000000000c",
		"test 3 /clear → new session":     "--resume ffffffff-0000-4000-8000-00000000000f --model opus --dangerously-skip-permissions",
		"test 14 headless continued once": "--resume eeeeeeee-0000-4000-8000-00000000000e -p",
	}
	for name, w := range checks {
		if !strings.Contains(calls, w) {
			t.Errorf("%s: no call containing %q", name, w)
		}
	}
	if strings.Contains(calls, "dddddddd-0000-4000-8000-00000000000d") {
		t.Errorf("test 3: the cleared session was resumed")
	}
	if strings.Count(calls, "eeeeeeee") != 1 {
		t.Errorf("test 14: headless run started %d times", strings.Count(calls, "eeeeeeee"))
	}
	for _, w := range []string{"Bash (npm test)", "Edit (", "Agent (explore code)", "devserver", "journaled.txt", "[REDACTED]"} {
		if !strings.Contains(calls, w) {
			t.Errorf("test 13/14: briefing lacks %q", w)
		}
	}
	if strings.Contains(calls, plantedSecret) {
		t.Errorf("test 18: secret leaked into the briefing")
	}
	for _, ln := range s.callsSince(n0) {
		_, args, ok := strings.Cut(ln, " :: ")
		if !ok {
			continue
		}
		flags, _, _ := strings.Cut(args, " -- ")
		for _, f := range strings.Fields(flags) {
			if f == "--continue" || f == "-c" {
				t.Errorf("never --continue: %s", ln)
			}
		}
	}
	// programs (test 14)
	if c := s.tm("display", "-p", "-t", "beta:0", "#{pane_current_command}"); c != "tail" {
		t.Errorf("test 14: dev/tail not restarted: %q", c)
	}
	if gb, _ := os.ReadFile(filepath.Join(s.dir, "git-calls.log")); strings.Count(string(gb), "push") != 1 {
		t.Errorf("test 14: git push re-run (calls: %q)", gb)
	}
	if !strings.Contains(s.tm("capture-pane", "-p", "-J", "-t", "beta:2"), "check before re-running") {
		t.Errorf("test 14: no never_auto banner in beta:2")
	}
	if !strings.Contains(s.tm("capture-pane", "-p", "-t", "beta:1"), "sleep 99999") {
		t.Errorf("test 14: ready-to-run command not offered in beta:1")
	}
	// test 10: recover
	rec := s.lz("recover", filepath.Join(work, "journaled.txt"))
	if b, _ := os.ReadFile(filepath.Join(work, "journaled.txt")); !strings.Contains(string(b), "good content written by the agent") {
		t.Errorf("test 10: recover failed: %s", rec)
	}

	// ---- test 5 / 6: restore again while everything still runs → no duplicates ----
	n1 := s.callCount()
	sess1 := s.tm("list-sessions", "-F", "#{session_name}")
	out = s.lz("restore")
	time.Sleep(3 * time.Second)
	if s.callCount() != n1 {
		t.Errorf("test 5/6: a second restore started claude again: %v", s.callsSince(n1))
	}
	if sess2 := s.tm("list-sessions", "-F", "#{session_name}"); sess2 != sess1 {
		t.Errorf("test 5/6: sessions duplicated:\n%s\nvs\n%s", sess1, sess2)
	}

	// ---- crash 2 within 2 minutes of the continue (test 16), corrupt newest snapshot (test 8) ----
	time.Sleep(1500 * time.Millisecond)
	s.lz("snapshot")
	prev := strings.TrimSpace(readFile(filepath.Join(s.dir, "latest")))
	s.tm("rename-window", "-t", "beta:3", "renamed-after")
	s.lz("snapshot")
	newest := strings.TrimSpace(readFile(filepath.Join(s.dir, "latest")))
	if newest == prev {
		t.Fatal("expected a new snapshot")
	}
	must(t, os.WriteFile(filepath.Join(s.dir, "snapshots", newest+".json"), []byte("{corrupt"), 0o600))
	s.crash()
	n2 := s.callCount()
	out = s.lz("restore")
	t.Log(out)
	if !strings.Contains(out, prev) {
		t.Errorf("test 8: did not fall back to %s", prev)
	}
	time.Sleep(6 * time.Second)
	calls = strings.Join(s.callsSince(n2), "\n")
	if strings.Contains(calls, "-- The machine lost power") {
		t.Errorf("test 16: continued again within 2 minutes (loop):\n%s", calls)
	}
	if !strings.Contains(calls, "--resume bbbbbbbb") {
		t.Errorf("test 16: agent not resumed at all after second crash")
	}
	if u := s.uuidOf(a); u != uA {
		t.Errorf("test 12: pane identity changed %s → %s", uA, u)
	}

	// ---- crash 3 with hold during the grace period (test 15) ----
	s.lz("snapshot")
	s.crash()
	must(t, os.Remove(filepath.Join(s.dir, "state", "continued.json")))
	n3 := s.callCount()
	go func() { time.Sleep(700 * time.Millisecond); s.lz("hold") }()
	s.lz("restore")
	time.Sleep(6 * time.Second)
	calls = strings.Join(s.callsSince(n3), "\n")
	if strings.Contains(calls, "-- The machine lost power") {
		t.Errorf("test 15: hold did not stop auto-continue:\n%s", calls)
	}
	if !strings.Contains(calls, "--resume bbbbbbbb") {
		t.Errorf("test 15: restore itself must still resume the session")
	}
	if c := s.tm("display", "-p", "-t", "beta:0", "#{pane_current_command}"); c == "tail" {
		t.Errorf("test 15: auto-restart ran despite hold")
	}
	if got := s.probe(a, `"$(fc -ln 1)"`); !strings.Contains(got, "echo hist-A-1") {
		t.Errorf("test 12: history lost after three crashes")
	}
	if got := s.probe(a, `"$MY_API_TOKEN"`); got != plantedSecret && os.Getenv("LAZARUS_TEST_NO_SECRETS") == "" {
		t.Errorf("test 12: secret lost after three crashes: %q", got)
	}

	// ---- test 18: no planted secret anywhere on disk under the state dir ----
	_ = filepath.Walk(s.dir, func(p string, fi os.FileInfo, err error) error {
		// home/ is the simulated user's own home (zsh's global history, the fake claude script): not Lazarus state
		if err != nil || fi.IsDir() || strings.Contains(p, "/probe-") || strings.HasSuffix(p, "claude-calls.log") ||
			strings.HasPrefix(p, s.home) {
			return nil
		}
		b, _ := os.ReadFile(p)
		if bytes.Contains(b, []byte(plantedSecret)) {
			t.Errorf("test 18: secret found in %s", p)
		}
		return nil
	})
	s.lz("secret", "del", uA, "MY_API_TOKEN")
}

func readFile(p string) string { b, _ := os.ReadFile(p); return string(b) }

func zshPath() string {
	if p, err := exec.LookPath("zsh"); err == nil {
		return p
	}
	return "/bin/zsh"
}
