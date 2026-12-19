//go:build linux

package linux

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderUnit(t *testing.T) {
	s := Systemd{Bin: "/home/u/my bin/lazarus", Env: map[string]string{"LAZARUS_HOME": "/home/u/.local/state/lazarus", "Q": `a"b%c`}}
	got := string(s.RenderUnit())
	for _, want := range []string{
		`ExecStart="/home/u/my bin/lazarus" daemon`,
		"Restart=always\n", "RestartSec=10\n", "Nice=10\n", "IOSchedulingClass=idle\n", "CPUSchedulingPolicy=batch\n",
		`Environment="GOMAXPROCS=2"`, `Environment="LAZARUS_HOME=/home/u/.local/state/lazarus"`, `Environment="Q=a\"b%%c"`,
		"[Install]\nWantedBy=default.target\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("unit lacks %q:\n%s", want, got)
		}
	}
	if string(s.RenderUnit()) != got {
		t.Fatal("not deterministic")
	}
	if q := quoteExec("/usr/bin/lazarus"); q != "/usr/bin/lazarus" {
		t.Fatal(q)
	}
}

func testUnitName(t *testing.T) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	n := "lazarus-test-" + hex.EncodeToString(b) + ".service"
	if n == DefaultUnit {
		t.Fatal("test must not use the real unit")
	}
	return n
}

func TestInstallIdempotentFake(t *testing.T) {
	d := t.TempDir()
	var calls []string
	active := false
	s := Systemd{Unit: testUnitName(t), Dir: d, Bin: "/usr/bin/lazarus", Systemctl: func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "is-active":
			if active {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), &exec.ExitError{}
		case "enable":
			active = true
		case "disable":
			active = false
		case "show":
			return []byte("ActiveState=active\nSubState=running\nMainPID=77\n"), nil
		}
		return nil, nil
	}}
	if st, _ := s.Status(); st != "not installed" {
		t.Fatal(st)
	}
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	u := s.unit()
	want := "is-active " + u + "|daemon-reload|enable --now " + u
	if strings.Join(calls, "|") != want {
		t.Fatalf("first install: %v", calls)
	}
	calls = nil
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, "|") != "is-active "+u {
		t.Fatalf("second install not a no-op: %v", calls)
	}
	if st, _ := s.Status(); st != "active (running) (pid 77)" {
		t.Fatal(st)
	}
	// a changed unit while active: rewrite, reload, restart
	calls = nil
	s.Env = map[string]string{"X": "1"}
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(calls, "|"), "daemon-reload|enable --now "+u+"|restart "+u) {
		t.Fatalf("changed install: %v", calls)
	}
	if err := s.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, u)); !os.IsNotExist(err) {
		t.Fatal("unit file left behind")
	}
	if err := s.Uninstall(); err != nil {
		t.Fatalf("second uninstall: %v", err)
	}
}

// TestInstallRealSystemdUser runs only where a systemd user manager is reachable. It uses
// a random unit name and never touches lazarus.service.
func TestInstallRealSystemdUser(t *testing.T) {
	if out, err := exec.Command("systemctl", "--user", "is-system-running").CombinedOutput(); err != nil &&
		!strings.Contains(string(out), "degraded") {
		t.Skipf("no systemd user manager: %v %s", err, strings.TrimSpace(string(out)))
	}
	bin := filepath.Join(t.TempDir(), "fake-lazarus")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 300\n"), 0o700) // #nosec G306 -- test script
	s := Systemd{Unit: testUnitName(t), Bin: bin}
	defer func() { _ = s.Uninstall() }()
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	st, err := s.Status()
	if err != nil || !strings.HasPrefix(st, "active") {
		t.Fatalf("status %q %v", st, err)
	}
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if err := s.Uninstall(); err != nil {
		t.Fatal(err)
	}
}
