//go:build linux

package linux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestParseStatOddComm(t *testing.T) {
	line := "4242 (we) ird) (x) S 1 4242 4242 34817 4300 4194304 0 0 0 0 1 2 0 0 20 0 1 0 123456 0 0 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0\n"
	s, err := ParseStat([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if s.PID != 4242 || s.Comm != "we) ird) (x" || s.State != 'S' || s.PPID != 1 || s.PGID != 4242 || s.TPGID != 4300 || s.StartTick != 123456 {
		t.Fatalf("%+v", s)
	}
	if TTYName(s.TTYNr) != "/dev/pts/1" { // 34817 = major 136, minor 1
		t.Fatalf("tty %q", TTYName(s.TTYNr))
	}
}

func TestTTYName(t *testing.T) {
	enc := func(maj, min uint64) uint64 { return (min & 0xff) | (maj << 8) | ((min &^ 0xff) << 12) }
	cases := map[uint64]string{
		0:             "",
		enc(136, 0):   "/dev/pts/0",
		enc(136, 300): "/dev/pts/300",
		enc(137, 2):   "/dev/pts/258",
		enc(4, 1):     "/dev/tty1",
		enc(4, 65):    "/dev/ttyS1",
		enc(5, 0):     "/dev/tty",
		enc(99, 1):    "",
	}
	for in, want := range cases {
		if got := TTYName(in); got != want {
			t.Errorf("TTYName(%#x) = %q, want %q", in, got, want)
		}
	}
}

func TestSelf(t *testing.T) {
	p := Procs{}
	pid := os.Getpid()
	a, err := p.Args(pid)
	if err != nil || len(a) == 0 || filepath.Base(a[0]) != filepath.Base(os.Args[0]) {
		t.Fatalf("args %v %v", a, err)
	}
	t.Setenv("LAZARUS_PROCS_TEST", "1")
	env, err := p.Env(pid)
	if err != nil || len(env) == 0 {
		t.Fatalf("env %v", err)
	}
	wd, _ := os.Getwd()
	if c, err := p.Cwd(pid); err != nil || c != wd {
		t.Fatalf("cwd %q %v want %q", c, err, wd)
	}
	if pp, err := p.Parent(pid); err != nil || pp != os.Getppid() {
		t.Fatalf("parent %d %v", pp, err)
	}
	st, err := p.StartTime(pid)
	if err != nil || time.Since(st) < 0 || time.Since(st) > 10*time.Minute {
		t.Fatalf("start %v %v", st, err)
	}
	if !p.Alive(pid) || p.Alive(0) || p.Alive(1<<30) {
		t.Fatal("alive")
	}
	tab, err := p.Table()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range tab {
		if e.PID == pid {
			found = e.PPID == os.Getppid() && e.Comm != "" && !e.StartedAt.IsZero()
		}
	}
	if !found {
		t.Fatal("self not in table")
	}
}

func TestZombieAndChildren(t *testing.T) {
	p := Procs{}
	sl := exec.Command("sleep", "30")
	if err := sl.Start(); err != nil {
		t.Skip("no sleep:", err)
	}
	defer func() { _ = sl.Process.Kill(); _ = sl.Wait() }()
	z := exec.Command("true")
	if err := z.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ { // wait until it has exited but is not reaped: a zombie
		s, err := p.stat(z.Process.Pid)
		if err == nil && s.State == 'Z' {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.Alive(z.Process.Pid) {
		t.Fatal("zombie counted as alive")
	}
	kids, err := p.Children(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ok := false
	for _, k := range kids {
		if k.PID == sl.Process.Pid && len(k.Argv) == 2 && k.Argv[1] == "30" && k.Cwd != "" {
			ok = true
		}
		if k.PID == z.Process.Pid {
			t.Fatal("zombie listed as child")
		}
	}
	if !ok {
		t.Fatalf("sleep child missing: %+v", kids)
	}
	_ = z.Wait()
}

// openPTY opens a pseudo-terminal pair without cgo.
func openPTY(t *testing.T) (*os.File, string) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no /dev/ptmx:", err)
	}
	var unlock int32
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, m.Fd(), unix.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		t.Fatal(e)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	return m, "/dev/pts/" + strconv.Itoa(n)
}

func TestForegroundOfAndTTY(t *testing.T) {
	m, name := openPTY(t)
	defer m.Close()
	s, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := exec.Command("sleep", "30")
	c.Stdin, c.Stdout, c.Stderr = s, s, s
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	var fg int
	for i := 0; i < 200; i++ {
		if fg, err = (Procs{}).ForegroundOf(name); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || fg != c.Process.Pid {
		t.Fatalf("foreground of %s = %d %v, want %d", name, fg, err, c.Process.Pid)
	}
	if got := TTYOf(c.Process.Pid); got != name {
		t.Fatalf("TTYOf = %q want %q", got, name)
	}
	tab, _ := Procs{}.Table()
	for _, e := range tab {
		if e.PID == c.Process.Pid && (e.TTY != name || e.TPGID != c.Process.Pid) {
			t.Fatalf("table entry %+v", e)
		}
	}
}
