//go:build linux

package app

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// runCountingForks runs cmd under `strace -f -c -e trace=process` and returns how many
// fork/vfork/clone/clone3 calls the child and its descendants made. Without strace (or
// ptrace permission) it returns an error and the bench reports the counter as unavailable.
func runCountingForks(cmd *exec.Cmd) (int, error) {
	strace, err := exec.LookPath("strace")
	if err != nil {
		return 0, errors.New("strace not installed")
	}
	tmp, err := os.CreateTemp("", "lazarus-strace-*")
	if err != nil {
		return 0, err
	}
	out := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(out) }()
	args := append([]string{"-f", "-c", "-e", "trace=process", "-o", out, "--", cmd.Path}, cmd.Args[1:]...)
	sc := exec.Command(strace, args...) // #nosec G204 -- benchmark command built by bench.go
	sc.Env, sc.Dir, sc.Stdin, sc.Stdout, sc.Stderr = cmd.Env, cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr
	if err := sc.Run(); err != nil {
		if b, _ := os.ReadFile(out); len(b) == 0 { // #nosec G304 -- our temp file
			return 0, fmt.Errorf("strace: %w", err)
		}
	}
	b, err := os.ReadFile(out) // #nosec G304 -- our temp file
	if err != nil {
		return 0, err
	}
	return parseStraceForks(b)
}

// parseStraceForks sums the calls column of fork-like syscalls in an `strace -c` summary.
func parseStraceForks(b []byte) (int, error) {
	n, table := 0, false
	s := bufio.NewScanner(bytes.NewReader(b))
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) > 0 && f[0] == "%" {
			table = true
			continue
		}
		if !table || len(f) < 5 {
			continue
		}
		switch f[len(f)-1] {
		case "fork", "vfork", "clone", "clone3":
			c, err := strconv.Atoi(f[3])
			if err != nil {
				return 0, fmt.Errorf("strace summary: %q", s.Text())
			}
			n += c
		}
	}
	if !table {
		return 0, errors.New("strace summary missing")
	}
	return n, nil
}

// energyImpact has no unprivileged Linux equivalent (powertop needs root): nothing to report.
func energyImpact(pid int) string { return "" }
