//go:build linux

package linux

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DefaultUnit is the systemd user unit of the Lazarus daemon.
const DefaultUnit = "lazarus.service"

// Systemd installs the daemon as a systemd user unit.
type Systemd struct {
	// Unit is the unit name; default DefaultUnit. Tests must use another name.
	Unit string
	// Dir holds the unit file; default $XDG_CONFIG_HOME/systemd/user (~/.config/systemd/user).
	Dir string
	// Bin is the absolute path of the lazarus binary; it is started as `Bin daemon`.
	Bin string
	// Env is extra environment for the daemon (GOMAXPROCS=2 is added unless set).
	Env map[string]string
	// Systemctl runs `systemctl --user <args>`; default exec.
	Systemctl func(args ...string) ([]byte, error)
}

func (s Systemd) unit() string {
	if s.Unit == "" {
		return DefaultUnit
	}
	return s.Unit
}

func (s Systemd) dir() (string, error) {
	if s.Dir != "" {
		return s.Dir, nil
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "systemd", "user"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("systemd: home dir: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

// UnitPath returns the path of the unit file.
func (s Systemd) UnitPath() (string, error) {
	d, err := s.dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, s.unit()), nil
}

func (s Systemd) systemctl(args ...string) ([]byte, error) {
	if s.Systemctl != nil {
		return s.Systemctl(args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput() // #nosec G204 -- fixed binary
	if err != nil {
		return out, fmt.Errorf("systemctl --user %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// quoteExec quotes one ExecStart word: specifiers (%) and variables ($) are escaped and
// words with spaces, quotes or backslashes are double-quoted.
func quoteExec(w string) string {
	w = strings.ReplaceAll(w, "%", "%%")
	w = strings.ReplaceAll(w, "$", "$$")
	if w != "" && !strings.ContainsAny(w, " \t\"'\\;") {
		return w
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(w) + `"`
}

// quoteEnv quotes one Environment= assignment.
func quoteEnv(k, v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "\n", `\n`)
	return `"` + r.Replace(k+"="+v) + `"`
}

// RenderUnit returns the unit file. Output is deterministic.
func (s Systemd) RenderUnit() []byte {
	env := map[string]string{"GOMAXPROCS": "2"}
	for k, v := range s.Env {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteString("# Written by `lazarus install`; removed by `lazarus uninstall`.\n")
	b.WriteString("[Unit]\nDescription=Lazarus: keep terminal sessions alive across crashes and reboots\n\n")
	b.WriteString("[Service]\nType=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s daemon\n", quoteExec(s.Bin))
	b.WriteString("Restart=always\nRestartSec=10\nNice=10\nIOSchedulingClass=idle\nCPUSchedulingPolicy=batch\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "Environment=%s\n", quoteEnv(k, env[k]))
	}
	b.WriteString("\n[Install]\nWantedBy=default.target\n")
	return b.Bytes()
}

func (s Systemd) active() bool {
	out, err := s.systemctl("is-active", s.unit())
	return err == nil && strings.TrimSpace(string(out)) == "active"
}

// Install writes the unit, reloads systemd and enables + starts it. It does nothing when the
// unit file is byte-identical and the service is active.
func (s Systemd) Install() error {
	if s.Bin == "" {
		return errors.New("systemd: Bin is empty")
	}
	path, err := s.UnitPath()
	if err != nil {
		return err
	}
	want := s.RenderUnit()
	have, rerr := os.ReadFile(path) // #nosec G304 -- our unit
	same := rerr == nil && bytes.Equal(have, want)
	wasActive := s.active()
	if same && wasActive {
		return nil
	}
	if !same {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- standard systemd dir
			return fmt.Errorf("systemd: mkdir: %w", err)
		}
		if err := writeAtomic(path, want, 0o644); err != nil {
			return err
		}
		if _, err := s.systemctl("daemon-reload"); err != nil {
			return err
		}
	}
	if _, err := s.systemctl("enable", "--now", s.unit()); err != nil {
		return err
	}
	if !same && wasActive {
		if _, err := s.systemctl("restart", s.unit()); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall stops and disables the unit and removes its file. Missing pieces are not errors.
func (s Systemd) Uninstall() error {
	path, err := s.UnitPath()
	if err != nil {
		return err
	}
	_, statErr := os.Stat(path)
	if statErr == nil || s.active() {
		if _, err := s.systemctl("disable", "--now", s.unit()); err != nil && s.active() {
			return err
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("systemd: remove unit: %w", err)
	}
	if statErr == nil {
		_, _ = s.systemctl("daemon-reload")
	}
	return nil
}

// Status returns "not installed", or e.g. "active (running) (pid 123)".
func (s Systemd) Status() (string, error) {
	path, err := s.UnitPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err != nil {
		return "not installed", nil
	}
	out, err := s.systemctl("show", "-p", "ActiveState", "-p", "SubState", "-p", "MainPID", s.unit())
	if err != nil {
		return "installed (systemd user manager unreachable)", nil
	}
	return ParseSystemctlShow(out), nil
}

// ParseSystemctlShow formats `systemctl show -p ActiveState -p SubState -p MainPID` output.
func ParseSystemctlShow(out []byte) string {
	kv := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			kv[k] = strings.TrimSpace(v)
		}
	}
	st := kv["ActiveState"]
	if st == "" {
		st = "unknown"
	}
	if kv["SubState"] != "" {
		st += " (" + kv["SubState"] + ")"
	}
	if p := kv["MainPID"]; p != "" && p != "0" {
		st += " (pid " + p + ")"
	}
	return st
}

// writeAtomic writes b to path via a temp file, fsync and rename.
func writeAtomic(path string, b []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("fsync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %w", path, err)
	}
	ok = true
	return nil
}
