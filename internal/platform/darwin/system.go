//go:build darwin

package darwin

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// System reports OS facts (boot time and boot identifier) read through sysctl.
type System struct{}

func bootTimeval() (*unix.Timeval, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return nil, fmt.Errorf("sysctl kern.boottime: %w", err)
	}
	return tv, nil
}

// BootTime returns the time the machine booted (sysctl kern.boottime).
func (System) BootTime() (time.Time, error) {
	tv, err := bootTimeval()
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(tv.Sec, int64(tv.Usec)*1000), nil
}

// BootID returns a string that identifies the current boot: "<sec>.<usec>" of kern.boottime.
func (System) BootID() (string, error) {
	tv, err := bootTimeval()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%06d", tv.Sec, tv.Usec), nil
}

// SleepConfig runs `pmset -g` (read only) and returns its settings as key/value pairs.
// It is used by `lazarus doctor` to report hibernation settings (Layer 0, §12).
func SleepConfig() (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/pmset", "-g").Output()
	if err != nil {
		return nil, fmt.Errorf("pmset -g: %w", err)
	}
	return ParsePmset(out), nil
}

// ParsePmset parses the output of `pmset -g` into key/value pairs. Header lines
// (ending in ":") are skipped; the value is everything after the first field.
func ParsePmset(out []byte) map[string]string {
	m := make(map[string]string)
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasSuffix(line, ":") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		m[f[0]] = strings.Join(f[1:], " ")
	}
	return m
}
