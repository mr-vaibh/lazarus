// Package ports declares the small interfaces the core uses to reach the OS, the terminal,
// the multiplexer, the agent (Claude Code) and the shell. Adapters implement them;
// internal/platform/fake implements all of them in memory for tests.
package ports

import (
	"context"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// Event is a notification from a terminal adapter.
type Event struct {
	Kind    string // layout | session | title | focus | terminated | connected | disconnected
	Session string
}

// Terminal is a terminal application with an API (iTerm2, kitty, WezTerm) or "none".
type Terminal interface {
	Name() string
	Available(ctx context.Context) bool
	Snapshot(ctx context.Context) (model.TerminalState, error)
	Subscribe(ctx context.Context, fn func(Event)) error
	Apply(ctx context.Context, acts []restore.TerminalAction) error
	SendText(ctx context.Context, sessionRef string, text string) error
}

// ScrollReader is implemented by terminals that can return a session's recent lines.
type ScrollReader interface {
	// LineCount is a cheap change signature for a session (e.g. total lines + cursor).
	LineCount(ctx context.Context, sessionRef string) (string, error)
	// Lines returns up to n most recent lines of scrollback + screen.
	Lines(ctx context.Context, sessionRef string, n int) (string, error)
}

// Multiplexer is tmux.
type Multiplexer interface {
	Servers(ctx context.Context) ([]string, error)
	Snapshot(ctx context.Context, server string) (model.MuxState, error)
	Apply(ctx context.Context, server string, acts []restore.MuxAction) error
	SendKeys(ctx context.Context, server, paneRef, text string, enter bool) error
}

// Agent is Claude Code.
type Agent interface {
	ParseHook(event string, stdin []byte, env map[string]string) (model.AgentEvent, error)
	ResumeCommand(s model.ClaudeSession, briefing string) []string
}

// Shell is zsh or bash.
type Shell interface {
	Name() string
	InitScript() string
	ParseState(b []byte) (model.ShellState, error)
	RestoreCommands(s model.ShellState) []string
}

// PowerEvent kinds.
const (
	PowerChanged      = "changed"
	PowerWillSleep    = "will-sleep"
	PowerDidWake      = "did-wake"
	PowerWillShutdown = "will-shutdown"
)

// PowerEvent is a power or sleep notification.
type PowerEvent struct {
	Kind   string
	Status policy.PowerStatus
}

// Power gives battery state and sleep notifications.
type Power interface {
	Subscribe(ctx context.Context, fn func(PowerEvent)) error
	Status() (policy.PowerStatus, error)
	SleepNow() error
}

// Secrets is the OS secret store (Keychain / Secret Service).
type Secrets interface {
	Put(key, val string) error
	Get(key string) (string, error)
	Delete(key string) error
}

// FSWatch watches directories and files.
type FSWatch interface {
	Watch(ctx context.Context, paths []string, fn func(path string)) error
}

// Cloner copies a file, copy-on-write when possible.
type Cloner interface {
	Clone(src, dst string) error
}

// Procs reads process information without forking.
type Procs interface {
	Args(pid int) ([]string, error)
	Cwd(pid int) (string, error)
	Env(pid int) ([]string, error)
	Children(pid int) ([]model.Process, error)
	ForegroundOf(tty string) (int, error)
	Alive(pid int) bool
	Parent(pid int) (int, error)
	StartTime(pid int) (time.Time, error)
	// Table lists every process with its tty in one call.
	Table() ([]model.ProcEntry, error)
}

// Service installs the background service.
type Service interface {
	Install() error
	Uninstall() error
	Status() (string, error)
}

// Paths are the config/state/runtime directories.
type Paths interface {
	State() string
	Config() string
	Runtime() string
}

// Notifier shows a desktop notification.
type Notifier interface {
	Notify(title, body string) error
}

// System bundles OS facts used by the core.
type System interface {
	BootID() (string, error)
	BootTime() (time.Time, error)
}
