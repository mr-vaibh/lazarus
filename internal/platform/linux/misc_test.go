//go:build linux

package linux

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCloneFile(t *testing.T) {
	d := t.TempDir()
	src := filepath.Join(d, "src")
	data := bytes.Repeat([]byte("lazarus "), 10000)
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(d, "dst")
	if err := (Cloner{}).Clone(src, dst); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	if fi, _ := os.Stat(dst); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := (Cloner{}).Clone(src, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing dst: %v", err)
	}
	if err := (Cloner{}).Clone(filepath.Join(d, "nope"), filepath.Join(d, "x")); err == nil {
		t.Fatal("missing src accepted")
	}
	if _, err := os.Stat(filepath.Join(d, "x")); err == nil {
		t.Fatal("dst created for missing src")
	}
}

func TestSystem(t *testing.T) {
	id, err := System{}.BootID()
	if err != nil || !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(id) {
		t.Fatalf("boot id %q %v", id, err)
	}
	bt, err := System{}.BootTime()
	if err != nil || bt.After(time.Now()) || bt.Year() < 2000 {
		t.Fatalf("boot time %v %v", bt, err)
	}
	sc, err := SleepConfig()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"mem_total_kb", "swap_total_kb", "swap_ge_ram", "can_hibernate", "hibernation", "summary"} {
		if _, ok := sc[k]; !ok {
			t.Errorf("SleepConfig missing %s: %v", k, sc)
		}
	}
	t.Logf("SleepConfig: %v", sc)
}

func TestParsers(t *testing.T) {
	m := ParseMeminfo([]byte("MemTotal:       16303428 kB\nSwapTotal:      20971516 kB\nHugePages_Total:       0\n"))
	if m["MemTotal"] != 16303428 || m["SwapTotal"] != 20971516 || m["HugePages_Total"] != 0 {
		t.Fatalf("%v", m)
	}
	if ResumeArg("BOOT_IMAGE=/vmlinuz root=UUID=x ro resume=UUID=abc quiet") != "UUID=abc" || ResumeArg("ro quiet") != "" {
		t.Fatal("resume")
	}
	if _, err := ParseBtime([]byte("cpu 1 2\nbtime 1700000000\n")); err != nil {
		t.Fatal(err)
	}
	h, s := summariseHibernation(map[string]string{"can_suspend_then_hibernate": "no", "can_hibernate": "no", "swap_ge_ram": "false",
		"swap_total_kb": "0", "mem_total_kb": "100"})
	if h != "no" || !strings.Contains(s, "swap 0 kB < RAM 100 kB") || !strings.Contains(s, "resume=") {
		t.Fatalf("%s %s", h, s)
	}
}

func TestSysfsPower(t *testing.T) {
	d := t.TempDir()
	mk := func(name string, kv map[string]string) {
		_ = os.MkdirAll(filepath.Join(d, name), 0o755)
		for k, v := range kv {
			_ = os.WriteFile(filepath.Join(d, name, k), []byte(v+"\n"), 0o644)
		}
	}
	mk("AC", map[string]string{"type": "Mains", "online": "0"})
	mk("BAT0", map[string]string{"type": "Battery", "capacity": "42", "status": "Discharging", "scope": "System"})
	mk("hidpp_battery_0", map[string]string{"type": "Battery", "capacity": "5", "scope": "Device"})
	st, err := Power{SysfsRoot: d}.sysfsStatus()
	if err != nil || !st.HasBattery || st.Percent != 42 || st.OnAC {
		t.Fatalf("%+v %v", st, err)
	}
	_ = os.WriteFile(filepath.Join(d, "AC", "online"), []byte("1\n"), 0o644)
	if st, _ := (Power{SysfsRoot: d}).sysfsStatus(); !st.OnAC {
		t.Fatal("mains online not seen")
	}
	e := t.TempDir()
	if st, _ := (Power{SysfsRoot: e}).sysfsStatus(); st.HasBattery || !st.OnAC || st.Percent != -1 {
		t.Fatalf("desktop %+v", st)
	}
}

func TestNotifierFallbackError(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		t.Skip("session bus present; not testing the failure path")
	}
	t.Setenv("PATH", t.TempDir()) // no notify-send
	if err := (Notifier{}).Notify("t", "b"); err == nil {
		t.Fatal("want error without D-Bus and notify-send")
	}
}
