//go:build darwin

package darwin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DefaultLabel is the launchd label of the Lazarus daemon.
const DefaultLabel = "com.lazarus.daemon"

// Launchd installs the daemon as a per-user launchd agent (gui/<uid> domain).
type Launchd struct {
	// Label is the launchd job label; default DefaultLabel.
	Label string
	// PlistDir is the directory holding the plist; default ~/Library/LaunchAgents.
	PlistDir string
	// Bin is the absolute path of the lazarus binary; it is started as `Bin daemon`.
	Bin string
	// Env is extra environment for the daemon (GOMAXPROCS=2 is added unless set).
	Env map[string]string
}

func (l Launchd) label() string {
	if l.Label == "" {
		return DefaultLabel
	}
	return l.Label
}

func (l Launchd) plistDir() (string, error) {
	if l.PlistDir != "" {
		return l.PlistDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("launchd: home dir: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

// PlistPath returns the path of the job's plist file.
func (l Launchd) PlistPath() (string, error) {
	dir, err := l.plistDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, l.label()+".plist"), nil
}

func (l Launchd) target() string { return fmt.Sprintf("gui/%d/%s", os.Getuid(), l.label()) }
func domain() string             { return fmt.Sprintf("gui/%d", os.Getuid()) }

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s)) // writes to a bytes.Buffer never fail
	return b.String()
}

// RenderPlist returns the launchd plist for the job. Output is deterministic.
func (l Launchd) RenderPlist() []byte {
	env := map[string]string{"GOMAXPROCS": "2"}
	for k, v := range l.Env {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	fmt.Fprintf(&b, "\t<key>Label</key>\n\t<string>%s</string>\n", xmlEsc(l.label()))
	fmt.Fprintf(&b, "\t<key>ProgramArguments</key>\n\t<array>\n\t\t<string>%s</string>\n\t\t<string>daemon</string>\n\t</array>\n", xmlEsc(l.Bin))
	b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", xmlEsc(k), xmlEsc(env[k]))
	}
	b.WriteString("\t</dict>\n")
	b.WriteString(`	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>ProcessType</key>
	<string>Background</string>
	<key>LowPriorityIO</key>
	<true/>
	<key>LowPriorityBackgroundIO</key>
	<true/>
	<key>Nice</key>
	<integer>10</integer>
	<key>StandardOutPath</key>
	<string>/dev/null</string>
	<key>StandardErrorPath</key>
	<string>/dev/null</string>
</dict>
</plist>
`)
	return b.Bytes()
}

func launchctl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput() // #nosec G204 -- fixed binary
	if err != nil {
		return out, fmt.Errorf("launchctl %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (l Launchd) loaded() bool {
	_, err := launchctl("print", l.target())
	return err == nil
}

// Install writes the plist and (re)loads the job. It does nothing when the plist on disk
// is identical and the job is already loaded.
func (l Launchd) Install() error {
	if l.Bin == "" {
		return errors.New("launchd: Bin is empty")
	}
	path, err := l.PlistPath()
	if err != nil {
		return err
	}
	want := l.RenderPlist()
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, want) && l.loaded() { // #nosec G304 -- our plist
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- LaunchAgents is world-readable by convention
		return fmt.Errorf("launchd: mkdir: %w", err)
	}
	if err := writeAtomic(path, want, 0o644); err != nil {
		return err
	}
	if err := l.bootout(); err != nil {
		return err
	}
	// bootstrap can briefly fail while a previous instance is still being torn down.
	var lastErr error
	for i := 0; i < 5; i++ {
		if _, lastErr = launchctl("bootstrap", domain(), path); lastErr == nil {
			return nil
		}
		time.Sleep(time.Duration(i+1) * 200 * time.Millisecond)
	}
	return fmt.Errorf("launchd: install: %w", lastErr)
}

// bootout unloads the job; a job that is not loaded is not an error.
func (l Launchd) bootout() error {
	if _, err := launchctl("bootout", l.target()); err != nil {
		if !l.loaded() {
			return nil
		}
		return fmt.Errorf("launchd: bootout: %w", err)
	}
	// wait until launchd has forgotten the job, so a following bootstrap succeeds.
	for i := 0; i < 20 && l.loaded(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// Uninstall unloads the job and removes its plist. Missing pieces are not errors.
func (l Launchd) Uninstall() error {
	if err := l.bootout(); err != nil {
		return err
	}
	path, err := l.PlistPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("launchd: remove plist: %w", err)
	}
	return nil
}

// Status returns "not installed", or the job state from `launchctl print`, e.g. "running (pid 123)".
func (l Launchd) Status() (string, error) {
	out, err := launchctl("print", l.target())
	if err != nil {
		path, perr := l.PlistPath()
		if perr == nil {
			if _, serr := os.Stat(path); serr == nil {
				return "not loaded", nil
			}
		}
		return "not installed", nil
	}
	return ParseLaunchctlPrint(out), nil
}

// ParseLaunchctlPrint extracts the top-level state and pid from `launchctl print` output.
func ParseLaunchctlPrint(out []byte) string {
	state, pid := "", ""
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		// top-level properties are indented by exactly one tab
		if !strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch k {
		case "state":
			if state == "" {
				state = v
			}
		case "pid":
			if pid == "" {
				pid = v
			}
		}
	}
	if state == "" {
		state = "unknown"
	}
	if pid != "" {
		return fmt.Sprintf("%s (pid %s)", state, pid)
	}
	return state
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
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
