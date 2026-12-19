package zsh

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// runZsh runs an interactive zsh (so precmd fires) reading commands from stdin.
func runZsh(t *testing.T, st, init, input string, env ...string) string {
	t.Helper()
	zd := t.TempDir()
	if err := os.WriteFile(filepath.Join(zd, ".zshrc"), []byte(init), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("zsh", "-i")
	cmd.Env = append([]string{"ZDOTDIR=" + zd, "HOME=" + zd, "PATH=/usr/bin:/bin", "TERM=dumb", "PS1="}, env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("zsh: %v\n%s", err, out)
	}
	return string(out)
}

func TestZshStateRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	st := t.TempDir()
	for _, d := range []string{"state/shell", "state/history", "state/restore"} {
		_ = os.MkdirAll(filepath.Join(st, d), 0o700)
	}
	sh := Shell{Bin: "/nonexistent/lazarus", StateDir: st, SecretPatterns: []string{"*TOKEN*"}}
	work := t.TempDir()
	// the identity is kept because a restore handed it to this shell
	_ = os.WriteFile(filepath.Join(st, "state/restore", "11111111-2222-4333-8444-555555555555.sh"), nil, 0o600)
	input := "cd " + work + "\nexport FOO='a b'\nalias ll='ls -l'\nmyfn() { echo hi; }\nexport MY_TOKEN=s3cret\necho done\n"
	runZsh(t, st, sh.InitScript(), input, "LAZARUS_PANE_UUID=11111111-2222-4333-8444-555555555555",
		"LAZARUS_RESTORE=11111111-2222-4333-8444-555555555555")
	b, err := os.ReadFile(filepath.Join(st, "state/shell/11111111-2222-4333-8444-555555555555.env"))
	if err != nil {
		t.Fatalf("no state file: %v", err)
	}
	s, err := sh.ParseState(b)
	if err != nil {
		t.Fatal(err)
	}
	if rp, _ := filepath.EvalSymlinks(work); s.Cwd != work && s.Cwd != rp {
		t.Errorf("cwd = %q", s.Cwd)
	}
	if s.Env["FOO"] != "a b" {
		t.Errorf("env FOO = %q (%v)", s.Env["FOO"], s.Env)
	}
	if _, ok := s.Env["MY_TOKEN"]; ok || strings.Contains(string(b), "s3cret") {
		t.Errorf("secret leaked into state file:\n%s", b)
	}
	if len(s.SecretVars) != 1 || s.SecretVars[0] != "MY_TOKEN" {
		t.Errorf("secret vars = %v", s.SecretVars)
	}
	if s.Aliases["ll"] != "ls -l" {
		t.Errorf("alias = %v", s.Aliases)
	}
	if !strings.Contains(s.Functions["myfn"], "echo hi") {
		t.Errorf("func = %v", s.Functions)
	}
	h, _ := os.ReadFile(filepath.Join(st, "state/history/11111111-2222-4333-8444-555555555555"))
	if !strings.Contains(string(h), "export FOO='a b'") {
		t.Errorf("history = %q", h)
	}
	// Restore into a fresh shell.
	s.PaneUUID = "11111111-2222-4333-8444-555555555555"
	s.SecretVars = nil
	script := strings.Join(sh.RestoreCommands(s), "\n") + "\n"
	_ = os.WriteFile(filepath.Join(st, "state/restore", s.PaneUUID+".sh"), []byte(script), 0o600)
	out := runZsh(t, st, sh.InitScript(), "echo \"PWD=$PWD FOO=$FOO\"; alias ll; myfn; fc -l -1\n",
		"LAZARUS_PANE_UUID="+s.PaneUUID, "LAZARUS_RESTORE="+s.PaneUUID)
	for _, want := range []string{"FOO=a b", "ll='ls -l'", "hi", "echo done"} {
		if !strings.Contains(out, want) {
			t.Errorf("restored shell output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "PWD="+filepath.Base(work)) && !strings.Contains(out, work) {
		t.Errorf("cwd not restored:\n%s", out)
	}
}

func TestIdentityLeakRegenerates(t *testing.T) {
	st := t.TempDir()
	sh := Shell{Bin: "/x", StateDir: st}
	out := runZsh(t, st, sh.InitScript(), "echo UUID=$LAZARUS_PANE_UUID\n",
		"LAZARUS_PANE_UUID=aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "LAZARUS_PANE_TTY=/dev/ttys001")
	if strings.Contains(out, "UUID=aaaaaaaa") || !strings.Contains(out, "UUID=") {
		t.Errorf("inherited uuid should be replaced: %s", out)
	}
}

var _ = model.ShellState{}
