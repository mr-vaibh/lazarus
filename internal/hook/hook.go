// Package hook is the fast path for `lazarus hook claude <event>` and `lazarus notify tmux <socket>`.
// It imports as little as possible, never talks to the daemon, writes small files atomically and
// always exits 0 so it can never block Claude or tmux (§7.1, budget < 10 ms).
package hook

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/agent/claudecode"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/resume"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// Deps are the OS functions the hook needs (injected so tests can fake them).
type Deps struct {
	Layout   fs.Layout
	Getenv   func(string) string
	Argv     func(pid int) ([]string, error)
	Clone    func(src, dst string) error
	Now      func() time.Time
	MaxFileB int64
	// Parent and Alive (optional) let the hook ignore claude processes started by the pane's
	// own claude (e.g. `claude -p` run from an agent's Bash tool inherits the pane identity).
	Parent func(pid int) (int, error)
	Alive  func(pid int) bool
}

// descendantOf reports whether pid is a (grand)child of anc.
func descendantOf(pid, anc int, parent func(int) (int, error)) bool {
	for i := 0; i < 32 && pid > 1; i++ {
		pp, err := parent(pid)
		if err != nil {
			return false
		}
		if pp == anc {
			return true
		}
		pid = pp
	}
	return false
}

// PaneUUID returns the pane's identity: LAZARUS_PANE_UUID, or one derived from where the pane
// is (for shells started before Lazarus was installed).
func PaneUUID(getenv func(string) string) string {
	if u := getenv("LAZARUS_PANE_UUID"); u != "" && validUUID(u) {
		return u
	}
	return locationUUID(getenv)
}

// locationUUID derives a pane identity from where the pane is ("" outside a known terminal).
func locationUUID(getenv func(string) string) string {
	loc := getenv("TMUX") + "|" + getenv("TMUX_PANE")
	if getenv("TMUX_PANE") == "" {
		switch {
		case getenv("ITERM_SESSION_ID") != "":
			loc = "iterm|" + getenv("ITERM_SESSION_ID")
		case getenv("KITTY_WINDOW_ID") != "":
			loc = "kitty|" + getenv("KITTY_LISTEN_ON") + "|" + getenv("KITTY_WINDOW_ID")
		case getenv("WEZTERM_PANE") != "":
			loc = "wezterm|" + getenv("WEZTERM_UNIX_SOCKET") + "|" + getenv("WEZTERM_PANE")
		default:
			return ""
		}
	}
	h := fs.HashBytes([]byte(loc))
	return "loc-" + h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func validUUID(u string) bool {
	if len(u) < 8 || len(u) > 64 {
		return false
	}
	for _, r := range u {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-') {
			return false
		}
	}
	return true
}

// Claude handles one Claude Code hook event.
func Claude(event string, stdin io.Reader, d Deps) error {
	if _, err := os.Stat(d.Layout.PausedFile()); err == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 64<<20))
	if err != nil {
		return err
	}
	ev, err := claudecode.Adapter{}.ParseHook(event, raw, nil)
	if err != nil {
		return err
	}
	ev.Time = d.Now()
	uuid := PaneUUID(d.Getenv)
	// LAZARUS_PANE_* can be inherited from elsewhere: a tmux server started from a Lazarus pane
	// gives that pane's identity to every pane it creates, and a claude run directly as a pane's
	// command has no shell to replace it. Keep it only if the pane's shell is this claude's ancestor.
	if d.Parent != nil && d.Getenv("LAZARUS_PANE_UUID") != "" {
		if sp, _ := strconv.Atoi(d.Getenv("LAZARUS_PANE_PID")); sp > 0 {
			cp, _ := strconv.Atoi(d.Getenv("CLAUDE_PID"))
			if cp == 0 {
				cp = os.Getppid()
			}
			if cp != sp && !descendantOf(cp, sp, d.Parent) {
				uuid = locationUUID(d.Getenv)
			}
		}
	}
	if uuid == "" {
		return errors.New("no pane identity (not in a terminal pane)")
	}
	// File journal first: the original must be cloned before the tool runs (§9.6).
	if claudecode.FileTools[ev.ToolName] && ev.FilePath != "" && filepath.IsAbs(ev.FilePath) {
		j := fs.Journal{Dir: d.Layout.JournalDir(), MaxFileBytes: d.MaxFileB, Clone: d.Clone}
		switch ev.Event {
		case "PreToolUse":
			_ = j.Record(ev.FilePath, "original", ev.SessionID, ev.Time)
		case "PostToolUse":
			_ = j.Record(ev.FilePath, "good", ev.SessionID, ev.Time)
		}
	}
	path := d.Layout.PaneFile(uuid)
	lk, err := fs.LockFile(path+".lock", 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = lk.Unlock() }()
	rec := &model.PaneRecord{SchemaVersion: model.SchemaVersion, PaneUUID: uuid}
	if b, err := os.ReadFile(path); err == nil { // #nosec G304 -- state path
		if r, err := model.DecodePane(b); err == nil {
			rec = r
		}
	}
	rec.SchemaVersion = model.SchemaVersion
	rec.PaneUUID = uuid
	if rec.Claude != nil && rec.Claude.PID > 0 && d.Parent != nil && d.Alive != nil {
		if cp, _ := strconv.Atoi(d.Getenv("CLAUDE_PID")); cp > 0 && cp != rec.Claude.PID &&
			d.Alive(rec.Claude.PID) && descendantOf(cp, rec.Claude.PID, d.Parent) {
			return nil // a nested claude run by the pane's claude: not the pane's session
		}
	}
	rec.Location = model.PaneLocation{TmuxSocket: socketOf(d.Getenv("TMUX")), TmuxPane: d.Getenv("TMUX_PANE"),
		ITermSession: d.Getenv("ITERM_SESSION_ID"), KittyWindow: d.Getenv("KITTY_WINDOW_ID"),
		WeztermPane: d.Getenv("WEZTERM_PANE")}
	claudecode.Apply(rec, ev)
	if rec.Claude != nil && (ev.Event == "SessionStart" || rec.Claude.PID == 0 || len(rec.Claude.Args) == 0) {
		pid, _ := strconv.Atoi(d.Getenv("CLAUDE_PID"))
		if pid == 0 {
			pid = os.Getppid()
		}
		// Only trust argv that is really claude's (a reused or exec'd pid must not wipe the flags).
		if argv, err := d.Argv(pid); err == nil && resume.IsClaudeArgv(argv) {
			if rec.Claude.PID != 0 && rec.Claude.PID != pid {
				// A different claude process now owns the session: move the pid-reuse guard forward.
				rec.Claude.StartedAt = ev.Time
			}
			rec.Claude.PID = pid
			rec.Claude.Args = claudecode.NormalizeArgv(argv)
			rec.Claude.Headless = claudecode.IsHeadless(rec.Claude.Args)
			// NormalizeArgv drops --permission-mode (hooks report the live mode); until a hook
			// reports one, keep the mode the process was started with.
			if rec.Claude.PermissionMode == "" {
				rec.Claude.PermissionMode = claudecode.PermissionModeOf(argv)
			}
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return fs.WriteAtomic(path, b)
}

// socketOf extracts the socket path from $TMUX ("/tmp/tmux-501/default,1234,0").
func socketOf(t string) string {
	if i := strings.IndexByte(t, ','); i >= 0 {
		return t[:i]
	}
	return t
}

// NotifyTmux marks a tmux server dirty. It creates (never rewrites) a flag file so the daemon's
// directory watch fires; if the flag already exists the daemon hasn't consumed it yet and we're done.
func NotifyTmux(l fs.Layout, socket string) error {
	name := "tmux." + fs.HashBytes([]byte(socket))[:16]
	p := filepath.Join(l.DirtyDir(), name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fs.FilePerm) // #nosec G304
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(l.DirtyDir(), fs.DirPerm); err != nil {
				return err
			}
			return NotifyTmux(l, socket)
		}
		return err
	}
	_, _ = f.WriteString(socket)
	return f.Close()
}
