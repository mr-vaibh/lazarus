//go:build darwin

// Package darwin implements the macOS adapters: processes (sysctl, libproc), power and sleep
// (IOKit), Keychain, kqueue file watching, clonefile, launchd and notifications.
// cgo is used only in this package.
package darwin

/*
#include <libproc.h>
#include <string.h>
#include <sys/proc_info.h>

static int lz_cwd(int pid, char *buf, int n) {
	struct proc_vnodepathinfo vpi;
	int r = proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &vpi, sizeof(vpi));
	if (r != sizeof(vpi)) return -1;
	strlcpy(buf, vpi.pvi_cdir.vip_path, n);
	return 0;
}
*/
import "C"

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Procs reads process information through sysctl and libproc; it never forks.
type Procs struct{}

// procArgs returns argv and env of pid via KERN_PROCARGS2.
func procArgs(pid int) ([]string, []string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, nil, fmt.Errorf("procargs2 %d: %w", pid, err)
	}
	return ParseProcArgs2(raw)
}

// ParseProcArgs2 decodes a KERN_PROCARGS2 buffer: int32 argc, exec path, NULs, argv, env.
func ParseProcArgs2(raw []byte) ([]string, []string, error) {
	if len(raw) < 4 {
		return nil, nil, errors.New("procargs2: short buffer")
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	rest := raw[4:]
	// skip exec path
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, nil, errors.New("procargs2: no exec path")
	}
	rest = rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	var argv, env []string
	for len(rest) > 0 {
		j := bytes.IndexByte(rest, 0)
		if j < 0 {
			j = len(rest)
		}
		s := string(rest[:j])
		if j < len(rest) {
			rest = rest[j+1:]
		} else {
			rest = nil
		}
		if len(argv) < argc {
			argv = append(argv, s)
			continue
		}
		if s == "" {
			break
		}
		env = append(env, s)
	}
	return argv, env, nil
}

// Args returns the full argv of pid.
func (Procs) Args(pid int) ([]string, error) {
	a, _, err := procArgs(pid)
	return a, err
}

// Env returns the environment of pid (only readable for our own processes).
func (Procs) Env(pid int) ([]string, error) {
	_, e, err := procArgs(pid)
	return e, err
}

// Cwd returns the working directory of pid.
func (Procs) Cwd(pid int) (string, error) {
	var buf [C.MAXPATHLEN]C.char
	if C.lz_cwd(C.int(pid), &buf[0], C.int(len(buf))) != 0 {
		return "", fmt.Errorf("cwd of %d unavailable", pid)
	}
	return C.GoString(&buf[0]), nil
}

func kinfo(pid int) (*unix.KinfoProc, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return nil, err
	}
	if int(k.Proc.P_pid) != pid {
		return nil, fmt.Errorf("process %d not found", pid)
	}
	return k, nil
}

// Alive reports whether pid exists (and is not a zombie).
func (Procs) Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	k, err := kinfo(pid)
	return err == nil && k.Proc.P_stat != 5 // SZOMB
}

// Parent returns the parent pid.
func (Procs) Parent(pid int) (int, error) {
	k, err := kinfo(pid)
	if err != nil {
		return 0, err
	}
	return int(k.Eproc.Ppid), nil
}

// StartTime returns when pid started.
func (Procs) StartTime(pid int) (time.Time, error) {
	k, err := kinfo(pid)
	if err != nil {
		return time.Time{}, err
	}
	tv := k.Proc.P_starttime
	return time.Unix(tv.Sec, int64(tv.Usec)*1000), nil
}

// AllProcs lists every process (one sysctl call).
func AllProcs() ([]model.Process, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	out := make([]model.Process, 0, len(ks))
	for i := range ks {
		k := &ks[i]
		out = append(out, model.Process{PID: int(k.Proc.P_pid), PPID: int(k.Eproc.Ppid), PGID: int(k.Eproc.Pgid),
			StartedAt: time.Unix(k.Proc.P_starttime.Sec, int64(k.Proc.P_starttime.Usec)*1000),
			Argv:      []string{cstr(k.Proc.P_comm[:])}})
	}
	return out, nil
}

func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// Children returns all descendants of pid with argv and cwd.
func (p Procs) Children(pid int) ([]model.Process, error) {
	all, err := AllProcs()
	if err != nil {
		return nil, err
	}
	kids := map[int][]model.Process{}
	for _, pr := range all {
		kids[pr.PPID] = append(kids[pr.PPID], pr)
	}
	var out []model.Process
	var walk func(int, int)
	walk = func(pp, depth int) {
		if depth > 8 {
			return
		}
		for _, c := range kids[pp] {
			if a, err := p.Args(c.PID); err == nil {
				c.Argv = a
			}
			if d, err := p.Cwd(c.PID); err == nil {
				c.Cwd = d
			}
			out = append(out, c)
			walk(c.PID, depth+1)
		}
	}
	walk(pid, 0)
	return out, nil
}

// ForegroundOf returns the foreground process group id of a tty (e.g. /dev/ttys003).
func (Procs) ForegroundOf(tty string) (int, error) {
	var st unix.Stat_t
	if err := unix.Stat(tty, &st); err != nil {
		return 0, fmt.Errorf("stat %s: %w", tty, err)
	}
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.tty", int(st.Rdev))
	if err != nil {
		return 0, err
	}
	for i := range ks {
		if ks[i].Eproc.Tpgid > 0 {
			return int(ks[i].Eproc.Tpgid), nil
		}
	}
	return 0, fmt.Errorf("no process on %s", tty)
}

// TTYProcs lists processes whose controlling terminal is tty (one sysctl call).
func TTYProcs(tty string) ([]model.Process, int, error) {
	var st unix.Stat_t
	if err := unix.Stat(tty, &st); err != nil {
		return nil, 0, err
	}
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.tty", int(st.Rdev))
	if err != nil {
		return nil, 0, err
	}
	fg := 0
	var out []model.Process
	for i := range ks {
		k := &ks[i]
		if k.Eproc.Tpgid > 0 {
			fg = int(k.Eproc.Tpgid)
		}
		out = append(out, model.Process{PID: int(k.Proc.P_pid), PPID: int(k.Eproc.Ppid), PGID: int(k.Eproc.Pgid),
			StartedAt: time.Unix(k.Proc.P_starttime.Sec, int64(k.Proc.P_starttime.Usec)*1000),
			Argv:      []string{cstr(k.Proc.P_comm[:])}})
	}
	return out, fg, nil
}

// TTYOf returns the controlling tty path of pid, or "".
func TTYOf(pid int) string {
	k, err := kinfo(pid)
	if err != nil || k.Eproc.Tdev == -1 {
		return ""
	}
	return devName(uint64(uint32(k.Eproc.Tdev)))
}

func devName(dev uint64) string {
	// ttys are /dev/ttysNNN with minor = NNN on macOS.
	minor := unix.Minor(dev)
	p := fmt.Sprintf("/dev/ttys%03d", minor)
	var st unix.Stat_t
	if unix.Stat(p, &st) == nil && uint64(st.Rdev) == dev {
		return p
	}
	ents, _ := os.ReadDir("/dev")
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "tty") {
			continue
		}
		q := "/dev/" + e.Name()
		if unix.Stat(q, &st) == nil && uint64(st.Rdev) == dev {
			return q
		}
	}
	return ""
}
