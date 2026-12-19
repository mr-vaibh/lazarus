//go:build darwin

package darwin

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "update golden files")

func TestRenderPlistGolden(t *testing.T) {
	l := Launchd{Bin: "/opt/lazarus/bin/lazarus", Env: map[string]string{"LAZARUS_HOME": "/Users/x/.lazarus", "A": "<&>"}}
	got := l.RenderPlist()
	golden := filepath.Join("testdata", "launchd.plist.golden")
	if *updateGolden {
		if err := os.WriteFile(golden, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("plist mismatch:\n%s", got)
	}
	if out, err := exec.Command("/usr/bin/plutil", "-lint", golden).CombinedOutput(); err != nil {
		t.Fatalf("plutil -lint: %v %s", err, out)
	}
}

func TestParseLaunchctlPrint(t *testing.T) {
	out := []byte("gui/501/com.lazarus.daemon = {\n\tactive count = 1\n\tpath = /x.plist\n\ttype = LaunchAgent\n\tstate = running\n\n\tprogram = /bin/lazarus\n\tendpoints = {\n\t\tstate = foo\n\t}\n\tpid = 4242\n}\n")
	if got := ParseLaunchctlPrint(out); got != "running (pid 4242)" {
		t.Fatalf("got %q", got)
	}
	if got := ParseLaunchctlPrint([]byte("x = {\n\tstate = not running\n}\n")); got != "not running" {
		t.Fatalf("got %q", got)
	}
}

// TestLaunchdIntegration loads a throwaway agent (never com.lazarus.daemon).
func TestLaunchdIntegration(t *testing.T) {
	if os.Getenv("LAZARUS_TEST_LAUNCHD") != "1" {
		t.Skip("set LAZARUS_TEST_LAUNCHD=1 to load a test launchd agent")
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	dir := t.TempDir()
	bin := filepath.Join(dir, "sleeper")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 300\n"), 0o700); err != nil { // #nosec G306 -- test script
		t.Fatal(err)
	}
	l := Launchd{Label: "com.lazarus.test." + hex.EncodeToString(b), PlistDir: dir, Bin: bin}
	if l.Label == DefaultLabel {
		t.Fatal("refusing to touch the real daemon")
	}
	t.Cleanup(func() {
		if err := l.Uninstall(); err != nil {
			t.Errorf("uninstall: %v", err)
		}
	})

	if s, err := l.Status(); err != nil || s != "not installed" {
		t.Fatalf("before install: %q %v", s, err)
	}
	if err := l.Install(); err != nil {
		t.Fatal(err)
	}
	var s string
	for i := 0; i < 30; i++ {
		s, _ = l.Status()
		if strings.HasPrefix(s, "running (pid ") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.HasPrefix(s, "running (pid ") {
		t.Fatalf("status after install: %q", s)
	}
	path, _ := l.PlistPath()
	st1, _ := os.Stat(path)
	if err := l.Install(); err != nil { // idempotent: nothing changes
		t.Fatal(err)
	}
	st2, _ := os.Stat(path)
	if !st1.ModTime().Equal(st2.ModTime()) || st1.Sys() == nil {
		t.Fatal("second install rewrote the plist")
	}
	if s2, _ := l.Status(); s2 != s {
		t.Fatalf("second install restarted the job: %q -> %q", s, s2)
	}
	if err := l.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if s, _ := l.Status(); s != "not installed" {
		t.Fatalf("after uninstall: %q", s)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("plist still present: %v", err)
	}
}
