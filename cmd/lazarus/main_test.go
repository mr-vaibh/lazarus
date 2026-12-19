package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestHookStartupBudget enforces the hook fast path budget (< 10 ms per run, §5) on the built binary.
func TestHookStartupBudget(t *testing.T) {
	bin, err := filepath.Abs("../../bin/lazarus")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skip("bin/lazarus not built (run make build)")
	}
	home := t.TempDir()
	payload := []byte(`{"session_id":"s1","transcript_path":"/nonexistent","cwd":"/tmp","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1","tool_input":{"command":"ls"}}`)
	run := func() time.Duration {
		cmd := exec.Command(bin, "hook", "claude", "PostToolUse")
		cmd.Env = []string{"LAZARUS_HOME=" + home, "LAZARUS_PANE_UUID=bench-uuid-0001", "CLAUDE_PID=1"}
		cmd.Stdin = bytes.NewReader(payload)
		t0 := time.Now()
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return time.Since(t0)
	}
	for i := 0; i < 3; i++ {
		run()
	}
	var total time.Duration
	const n = 20
	for i := 0; i < n; i++ {
		total += run()
	}
	avg := total / n
	// Process creation by the caller (fork/exec/wait) is paid by any hook, even /usr/bin/true;
	// the budget is what the hook itself adds on top.
	var base time.Duration
	for i := 0; i < n; i++ {
		t0 := time.Now()
		_ = exec.Command("/usr/bin/true").Run()
		base += time.Since(t0)
	}
	base /= n
	t.Logf("hook run avg %v (spawn baseline /usr/bin/true %v, net %v)", avg, base, avg-base)
	if avg-base > 10*time.Millisecond {
		t.Fatalf("hook run net %v exceeds 10 ms budget", avg-base)
	}
	// notify tmux
	t0 := time.Now()
	cmd := exec.Command(bin, "notify", "tmux", "/tmp/sock")
	cmd.Env = []string{"LAZARUS_HOME=" + home}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 20*time.Millisecond {
		t.Fatalf("notify took %v", d)
	}
}
