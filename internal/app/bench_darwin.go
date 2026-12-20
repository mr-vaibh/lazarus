//go:build darwin

package app

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// runCountingForks runs cmd and counts fork() calls made by its process (kqueue NOTE_FORK).
func runCountingForks(cmd *exec.Cmd) (int, error) {
	stdin := cmd.Stdin
	pr, pw, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	cmd.Stdin = pr
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	_ = pr.Close()
	kq, err := unix.Kqueue()
	if err != nil {
		_ = pw.Close()
		_ = cmd.Wait()
		return 0, err
	}
	defer func() { _ = unix.Close(kq) }()
	ev := unix.Kevent_t{Ident: uint64(cmd.Process.Pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_CLEAR,
		Fflags: unix.NOTE_FORK | unix.NOTE_EXIT}
	if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
		_ = pw.Close()
		_ = cmd.Wait()
		return 0, err
	}
	// The shell is now waiting for input (rc files done); send the benchmark.
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				_, _ = pw.Write(buf[:n])
			}
			if err != nil {
				break
			}
		}
		_ = pw.Close()
	}()
	forks := 0
	evs := make([]unix.Kevent_t, 8)
	ts := unix.NsecToTimespec(int64(60 * time.Second))
	for {
		n, err := unix.Kevent(kq, nil, evs, &ts)
		if err != nil && err != unix.EINTR {
			break
		}
		if n == 0 {
			break
		}
		done := false
		for _, e := range evs[:n] {
			if e.Fflags&unix.NOTE_FORK != 0 {
				forks++
			}
			if e.Fflags&unix.NOTE_EXIT != 0 {
				done = true
			}
		}
		if done {
			break
		}
	}
	_ = cmd.Wait()
	// The final `print $(( ))` line in the benchmark is arithmetic, not a command substitution:
	// zsh may still fork once for the closing pipeline on some versions; report raw count.
	return forks, nil
}

// energyImpact reads the POWER column of macOS top for pid.
func energyImpact(pid int) string {
	out, err := exec.Command("/usr/bin/top", "-l", "2", "-s", "1", "-pid", strconv.Itoa(pid), "-stats", "pid,power").Output() // #nosec G204
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := strings.Fields(lines[len(lines)-1])
	if len(last) == 2 && last[0] == strconv.Itoa(pid) {
		return last[1]
	}
	return ""
}
