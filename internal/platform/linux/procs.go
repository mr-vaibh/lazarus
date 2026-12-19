//go:build linux

// Package linux implements the Linux adapters in pure Go (CGO_ENABLED=0): processes (/proc),
// power and sleep (UPower + logind over D-Bus), Secret Service, inotify file watching,
// FICLONE reflink copies, a systemd user unit and desktop notifications.
package linux

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Procs reads process information from /proc; it never forks.
type Procs struct {
	// Root is the procfs mount point; default "/proc" (tests may point it elsewhere).
	Root string
}

func (p Procs) root() string {
	if p.Root == "" {
		return "/proc"
	}
	return p.Root
}

func (p Procs) path(pid int, name string) string {
	return filepath.Join(p.root(), strconv.Itoa(pid), name)
}

// splitNUL splits a NUL-separated /proc buffer, dropping the trailing empty element.
func splitNUL(b []byte) []string {
	b = bytes.TrimRight(b, "\x00")
	if len(b) == 0 {
		return nil
	}
	parts := bytes.Split(b, []byte{0})
	out := make([]string, len(parts))
	for i, s := range parts {
		out[i] = string(s)
	}
	return out
}

// Args returns the full argv of pid (/proc/<pid>/cmdline). Kernel threads have no argv.
func (p Procs) Args(pid int) ([]string, error) {
	b, err := os.ReadFile(p.path(pid, "cmdline"))
	if err != nil {
		return nil, fmt.Errorf("cmdline of %d: %w", pid, err)
	}
	return splitNUL(b), nil
}

// Env returns the environment of pid (only readable for our own processes).
func (p Procs) Env(pid int) ([]string, error) {
	b, err := os.ReadFile(p.path(pid, "environ"))
	if err != nil {
		return nil, fmt.Errorf("environ of %d: %w", pid, err)
	}
	return splitNUL(b), nil
}

// Cwd returns the working directory of pid.
func (p Procs) Cwd(pid int) (string, error) {
	d, err := os.Readlink(p.path(pid, "cwd"))
	if err != nil {
		return "", fmt.Errorf("cwd of %d: %w", pid, err)
	}
	return strings.TrimSuffix(d, " (deleted)"), nil
}

// Stat is the part of /proc/<pid>/stat that Lazarus uses.
type Stat struct {
	PID       int
	Comm      string
	State     byte
	PPID      int
	PGID      int
	Session   int
	TTYNr     uint64
	TPGID     int
	StartTick uint64 // field 22: clock ticks after boot
}

// ParseStat decodes /proc/<pid>/stat. comm may contain spaces and ')' so the
// last ')' ends it.
func ParseStat(b []byte) (Stat, error) {
	var s Stat
	open := bytes.IndexByte(b, '(')
	cl := bytes.LastIndexByte(b, ')')
	if open < 0 || cl < open {
		return s, errors.New("stat: malformed")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:open])))
	if err != nil {
		return s, fmt.Errorf("stat: pid: %w", err)
	}
	s.PID, s.Comm = pid, string(b[open+1:cl])
	f := strings.Fields(string(b[cl+1:]))
	// f[0] is field 3 (state); field n is f[n-3].
	if len(f) < 20 {
		return s, errors.New("stat: short")
	}
	s.State = f[0][0]
	ints := []*int{&s.PPID, &s.PGID, &s.Session}
	for i, dst := range ints {
		if *dst, err = strconv.Atoi(f[1+i]); err != nil {
			return s, fmt.Errorf("stat: field %d: %w", 4+i, err)
		}
	}
	tty, err := strconv.ParseInt(f[4], 10, 64)
	if err != nil {
		return s, fmt.Errorf("stat: tty_nr: %w", err)
	}
	s.TTYNr = uint64(uint32(tty)) // #nosec G115 -- tty_nr is a 32-bit dev_t encoding
	if s.TPGID, err = strconv.Atoi(f[5]); err != nil {
		return s, fmt.Errorf("stat: tpgid: %w", err)
	}
	if s.StartTick, err = strconv.ParseUint(f[19], 10, 64); err != nil {
		return s, fmt.Errorf("stat: starttime: %w", err)
	}
	return s, nil
}

func (p Procs) stat(pid int) (Stat, error) {
	if pid <= 0 {
		return Stat{}, fmt.Errorf("invalid pid %d", pid)
	}
	b, err := os.ReadFile(p.path(pid, "stat"))
	if err != nil {
		return Stat{}, fmt.Errorf("stat of %d: %w", pid, err)
	}
	return ParseStat(b)
}

// TTYName maps an encoded tty_nr (as in /proc/<pid>/stat) to a device path, or "".
// Pseudo-terminals (majors 136–143) become /dev/pts/N; major 4 is the virtual consoles
// (/dev/ttyN) and serial ports (/dev/ttySN).
func TTYName(ttyNr uint64) string {
	if ttyNr == 0 {
		return ""
	}
	major := (ttyNr >> 8) & 0xfff
	minor := (ttyNr & 0xff) | ((ttyNr >> 12) & 0xfff00)
	switch {
	case major >= 136 && major <= 143:
		return "/dev/pts/" + strconv.FormatUint((major-136)*256+minor, 10)
	case major == 4 && minor < 64:
		return "/dev/tty" + strconv.FormatUint(minor, 10)
	case major == 4:
		return "/dev/ttyS" + strconv.FormatUint(minor-64, 10)
	case major == 5 && minor == 0:
		return "/dev/tty"
	case major == 5 && minor == 1:
		return "/dev/console"
	}
	return ""
}

var (
	clkOnce sync.Once
	clkTck  uint64 = 100
)

// clockTicks returns AT_CLKTCK from the auxiliary vector (sysconf(_SC_CLK_TCK) without cgo).
func clockTicks() uint64 {
	clkOnce.Do(func() {
		b, err := os.ReadFile("/proc/self/auxv")
		if err != nil {
			return
		}
		const atClkTck = 17
		for i := 0; i+16 <= len(b); i += 16 {
			k := binary.NativeEndian.Uint64(b[i:])
			v := binary.NativeEndian.Uint64(b[i+8:])
			if k == 0 {
				break
			}
			if k == atClkTck && v > 0 {
				clkTck = v
			}
		}
	})
	return clkTck
}

func (p Procs) startTime(s Stat) (time.Time, error) {
	bt, err := bootTime(filepath.Join(p.root(), "stat"))
	if err != nil {
		return time.Time{}, err
	}
	hz := clockTicks()
	sec := s.StartTick / hz
	ns := (s.StartTick % hz) * uint64(time.Second) / hz
	return bt.Add(time.Duration(sec)*time.Second + time.Duration(ns)), nil // #nosec G115 -- uptime fits
}

// Alive reports whether pid exists and is not a zombie.
func (p Procs) Alive(pid int) bool {
	s, err := p.stat(pid)
	return err == nil && s.State != 'Z' && s.State != 'X' && s.State != 'x'
}

// Parent returns the parent pid.
func (p Procs) Parent(pid int) (int, error) {
	s, err := p.stat(pid)
	if err != nil {
		return 0, err
	}
	return s.PPID, nil
}

// StartTime returns when pid started (stat field 22 + boot time).
func (p Procs) StartTime(pid int) (time.Time, error) {
	s, err := p.stat(pid)
	if err != nil {
		return time.Time{}, err
	}
	return p.startTime(s)
}

// TTYOf returns the controlling tty path of pid, or "".
func TTYOf(pid int) string {
	s, err := Procs{}.stat(pid)
	if err != nil {
		return ""
	}
	return TTYName(s.TTYNr)
}

// allStats reads /proc/<pid>/stat of every process.
func (p Procs) allStats() ([]Stat, error) {
	ents, err := os.ReadDir(p.root())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.root(), err)
	}
	out := make([]Stat, 0, len(ents))
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		s, err := p.stat(pid)
		if err != nil {
			continue // exited meanwhile
		}
		out = append(out, s)
	}
	return out, nil
}

// Table lists every process with its controlling tty (one pass over /proc).
func (p Procs) Table() ([]model.ProcEntry, error) {
	sts, err := p.allStats()
	if err != nil {
		return nil, err
	}
	bt, err := bootTime(filepath.Join(p.root(), "stat"))
	if err != nil {
		return nil, err
	}
	hz := clockTicks()
	out := make([]model.ProcEntry, 0, len(sts))
	for _, s := range sts {
		if s.State == 'Z' {
			continue
		}
		start := bt.Add(time.Duration(s.StartTick/hz)*time.Second + time.Duration((s.StartTick%hz)*uint64(time.Second)/hz)) // #nosec G115
		out = append(out, model.ProcEntry{PID: s.PID, PPID: s.PPID, PGID: s.PGID, TPGID: s.TPGID,
			TTY: TTYName(s.TTYNr), Comm: s.Comm, StartedAt: start})
	}
	return out, nil
}

// Children returns all descendants of pid with argv and cwd.
func (p Procs) Children(pid int) ([]model.Process, error) {
	sts, err := p.allStats()
	if err != nil {
		return nil, err
	}
	kids := map[int][]Stat{}
	for _, s := range sts {
		if s.State != 'Z' {
			kids[s.PPID] = append(kids[s.PPID], s)
		}
	}
	var out []model.Process
	var walk func(int, int)
	walk = func(pp, depth int) {
		if depth > 8 {
			return
		}
		for _, s := range kids[pp] {
			c := model.Process{PID: s.PID, PPID: s.PPID, PGID: s.PGID, Argv: []string{s.Comm}}
			if t, err := p.startTime(s); err == nil {
				c.StartedAt = t
			}
			if a, err := p.Args(s.PID); err == nil && len(a) > 0 {
				c.Argv = a
			}
			if d, err := p.Cwd(s.PID); err == nil {
				c.Cwd = d
			}
			out = append(out, c)
			walk(s.PID, depth+1)
		}
	}
	walk(pid, 0)
	return out, nil
}

// ForegroundOf returns the foreground process group id of a tty (e.g. /dev/pts/3).
// TIOCGPGRP only works on our own controlling terminal, so /proc is scanned instead.
func (p Procs) ForegroundOf(tty string) (int, error) {
	if real, err := filepath.EvalSymlinks(tty); err == nil {
		tty = real
	}
	sts, err := p.allStats()
	if err != nil {
		return 0, err
	}
	for _, s := range sts {
		if s.TPGID > 0 && TTYName(s.TTYNr) == tty {
			return s.TPGID, nil
		}
	}
	return 0, fmt.Errorf("no process on %s", tty)
}
