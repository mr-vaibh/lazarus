//go:build linux

package linux

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// System reports OS facts read from /proc.
type System struct{}

// BootID returns /proc/sys/kernel/random/boot_id (a fresh UUID every boot).
func (System) BootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("boot_id: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// BootTime returns the boot time (btime in /proc/stat).
func (System) BootTime() (time.Time, error) { return bootTime("/proc/stat") }

func bootTime(statPath string) (time.Time, error) {
	b, err := os.ReadFile(statPath) // #nosec G304 -- procfs path
	if err != nil {
		return time.Time{}, fmt.Errorf("read %s: %w", statPath, err)
	}
	return ParseBtime(b)
}

// ParseBtime extracts the btime line of /proc/stat.
func ParseBtime(b []byte) (time.Time, error) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "btime "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("btime: %w", err)
			}
			return time.Unix(n, 0), nil
		}
	}
	return time.Time{}, fmt.Errorf("btime not found in /proc/stat")
}

// ParseMeminfo returns the kB values of /proc/meminfo keyed by field name.
func ParseMeminfo(b []byte) map[string]int64 {
	m := map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			m[k] = n
		}
	}
	return m
}

// ResumeArg returns the resume= value of a kernel command line, or "".
func ResumeArg(cmdline string) string {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, "resume="); ok {
			return v
		}
	}
	return ""
}

// SleepConfig summarises hibernation availability (read only): logind CanHibernate and
// CanSuspendThenHibernate, swap total vs RAM from /proc/meminfo and resume= on the kernel
// command line. Keys: can_hibernate, can_suspend_then_hibernate, mem_total_kb,
// swap_total_kb, swap_ge_ram, resume, hibernation (yes|no) and summary.
func SleepConfig() (map[string]string, error) {
	m := map[string]string{}
	mi, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, fmt.Errorf("meminfo: %w", err)
	}
	mem := ParseMeminfo(mi)
	m["mem_total_kb"] = strconv.FormatInt(mem["MemTotal"], 10)
	m["swap_total_kb"] = strconv.FormatInt(mem["SwapTotal"], 10)
	swapOK := mem["SwapTotal"] >= mem["MemTotal"] && mem["MemTotal"] > 0
	m["swap_ge_ram"] = strconv.FormatBool(swapOK)
	if cl, err := os.ReadFile("/proc/cmdline"); err == nil {
		m["resume"] = ResumeArg(string(cl))
	}
	m["can_hibernate"], m["can_suspend_then_hibernate"] = "unknown", "unknown"
	if c, err := systemBus(); err == nil {
		if v, err := logindCan(c, "CanHibernate"); err == nil {
			m["can_hibernate"] = v
		}
		if v, err := logindCan(c, "CanSuspendThenHibernate"); err == nil {
			m["can_suspend_then_hibernate"] = v
		}
		_ = c.Close()
	}
	m["hibernation"], m["summary"] = summariseHibernation(m)
	return m, nil
}

func summariseHibernation(m map[string]string) (string, string) {
	if m["can_suspend_then_hibernate"] == "yes" {
		return "yes", "hibernation configured: Layer 0 uses `systemctl suspend-then-hibernate`"
	}
	var why []string
	if m["can_hibernate"] != "yes" {
		why = append(why, "logind CanHibernate="+m["can_hibernate"])
	}
	if m["swap_ge_ram"] != "true" {
		why = append(why, fmt.Sprintf("swap %s kB < RAM %s kB", m["swap_total_kb"], m["mem_total_kb"]))
	}
	if m["resume"] == "" {
		why = append(why, "no resume= on the kernel command line")
	}
	if len(why) == 0 {
		why = append(why, "CanSuspendThenHibernate="+m["can_suspend_then_hibernate"])
	}
	return "no", "hibernation not configured (" + strings.Join(why, "; ") + "): Layer 0 only takes a final snapshot and suspends"
}
