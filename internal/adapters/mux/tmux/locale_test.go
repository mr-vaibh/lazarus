package tmux

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The daemon runs under launchd with no locale. Snapshot must still see every session
// (regression: tmux printed the \x1f separator as "_" and snapshots recorded no sessions).
func TestSnapshotWithoutLocale(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	for _, k := range []string{"LANG", "LC_ALL", "LC_CTYPE"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	dir, err := os.MkdirTemp("/tmp", "lzt") // short path: unix socket names are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	tm := func(args ...string) {
		t.Helper()
		c := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...) // #nosec G204
		c.Env = cleanEnv(os.Environ())
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
	}
	tm("new-session", "-d", "-s", "work", "-n", "editor", "/bin/sh")
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", sock, "kill-server").Run() }) // #nosec G204 -- our socket
	tm("new-window", "-t", "work", "-n", "logs", "/bin/sh")

	st, err := New().Snapshot(context.Background(), sock)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Sessions) != 1 || st.Sessions[0].Name != "work" || len(st.Sessions[0].Windows) != 2 {
		t.Fatalf("snapshot without locale = %+v, want session work with 2 windows", st.Sessions)
	}
	if w := st.Sessions[0].Windows[1]; w.Name != "logs" || len(w.Panes) != 1 {
		t.Fatalf("window 1 = %+v", w)
	}
}
