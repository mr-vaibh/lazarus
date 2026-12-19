// Package app wires adapters to the core (composition root) and implements every command.
package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/mr-vaibh/lazarus/internal/adapters/agent/claudecode"
	"github.com/mr-vaibh/lazarus/internal/adapters/mux/tmux"
	"github.com/mr-vaibh/lazarus/internal/adapters/shell/bash"
	"github.com/mr-vaibh/lazarus/internal/adapters/shell/zsh"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/core/resume"
	llog "github.com/mr-vaibh/lazarus/internal/log"
	"github.com/mr-vaibh/lazarus/internal/platform"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// Version info, set by main.
var (
	Version = "dev"
	Commit  = "none"
)

// App is the composition root.
type App struct {
	L     fs.Layout
	Cfg   policy.Config
	P     platform.Bundle
	Tmux  *tmux.Adapter
	Agent claudecode.Adapter
	Bin   string
	Log   *slog.Logger
	Out   io.Writer
	Err   io.Writer
	Now   func() time.Time
	// SecretsInChild: the daemon touches the secret store only from child processes.
	SecretsInChild bool
	// SleepDelay overrides the 30 s Layer 0 countdown (tests).
	SleepDelay time.Duration
	// TermOverride, if set, replaces terminal selection (tests).
	TermOverride func() (ports.Terminal, ports.ScrollReader, string)
	store        *fs.Store
}

// New builds the app from the environment.
func New() (*App, error) {
	l := fs.DefaultLayout()
	cfg, err := LoadConfig(l.ConfigFile())
	a := &App{L: l, Cfg: cfg, P: platform.New(), Out: os.Stdout, Err: os.Stderr, Now: time.Now}
	a.Bin = selfPath()
	a.Tmux = tmux.New()
	a.Tmux.IsSecretName = func(n string) bool { return resume.SecretName(n, a.Cfg.SecretNamePatterns) }
	a.Tmux.LooksSecret = resume.LooksSecret
	if s := os.Getenv("LAZARUS_TMUX_SOCKETS"); s != "" {
		a.Tmux.Sockets = strings.Split(s, ",")
	}
	a.store = &fs.Store{L: l, Keep: cfg.KeepSnapshots}
	_ = os.MkdirAll(l.StateDir, fs.DirPerm)
	a.Log = llog.New(l.LogFile(), nil, llog.Level())
	return a, err
}

func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return "lazarus"
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

// LoadConfig reads config.toml; a missing file gives the defaults. Unknown keys are errors.
func LoadConfig(path string) (policy.Config, error) {
	cfg := policy.Defaults()
	b, err := os.ReadFile(path) // #nosec G304 -- config path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read config: %w", err)
	}
	dec := toml.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		var sm *toml.StrictMissingError
		if errors.As(err, &sm) {
			return policy.Defaults(), fmt.Errorf("config %s: unknown key(s):\n%s", path, sm.String())
		}
		var de *toml.DecodeError
		if errors.As(err, &de) {
			row, col := de.Position()
			return policy.Defaults(), fmt.Errorf("config %s:%d:%d: %s", path, row, col, de.Error())
		}
		return policy.Defaults(), fmt.Errorf("config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return policy.Defaults(), fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Store returns the snapshot store.
func (a *App) Store() *fs.Store { return a.store }

// Shells returns the shell adapters.
func (a *App) Shells(pendingCheck bool) map[string]restore.ShellScripter {
	return map[string]restore.ShellScripter{
		"zsh":  zsh.Shell{Bin: a.Bin, StateDir: a.L.StateDir, SecretPatterns: a.Cfg.SecretNamePatterns, PendingCheck: pendingCheck},
		"bash": bash.Shell{Bin: a.Bin, StateDir: a.L.StateDir, SecretPatterns: a.Cfg.SecretNamePatterns, PendingCheck: pendingCheck},
	}
}

// ReadPaneFiles loads every state/panes/*.json.
func (a *App) ReadPaneFiles() map[string]model.PaneRecord {
	out := map[string]model.PaneRecord{}
	ents, _ := os.ReadDir(a.L.PanesDir())
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") || strings.HasPrefix(n, ".") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(a.L.PanesDir(), n)) // #nosec G304
		if err != nil {
			continue
		}
		r, err := model.DecodePane(b)
		if err != nil || r.PaneUUID == "" {
			continue
		}
		out[r.PaneUUID] = *r
	}
	return out
}

// ReadShellFiles loads every state/shell/*.env.
func (a *App) ReadShellFiles() map[string]model.ShellState {
	out := map[string]model.ShellState{}
	sh := zsh.Shell{}
	ents, _ := os.ReadDir(a.L.ShellDir())
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".env") || strings.HasPrefix(n, ".") {
			continue
		}
		p := filepath.Join(a.L.ShellDir(), n)
		b, err := os.ReadFile(p) // #nosec G304
		if err != nil {
			continue
		}
		st, err := sh.ParseState(b)
		if err != nil {
			continue
		}
		u := strings.TrimSuffix(n, ".env")
		st.PaneUUID = u
		if fi, err := e.Info(); err == nil {
			st.UpdatedAt = fi.ModTime()
		}
		out[u] = st
	}
	return out
}

// BootID returns the current boot id.
func (a *App) BootID() string {
	id, err := a.P.System.BootID()
	if err != nil {
		return "unknown"
	}
	return id
}

// Metas lists snapshot metadata for the pending rules.
func (a *App) Metas() ([]fs.Manifest, []policy.SnapMeta) {
	ms, _ := a.store.List()
	out := make([]policy.SnapMeta, len(ms))
	for i, m := range ms {
		out[i] = policy.SnapMeta{ID: m.ID, BootID: m.BootID, TerminalRunning: m.TerminalRunning, RestoredInBoot: m.RestoredInBoot}
	}
	return ms, out
}

// UpdatePendingPointer writes or removes the `pending` file (checked by the shell with a builtin test).
func (a *App) UpdatePendingPointer() string {
	_, metas := a.Metas()
	c := policy.PendingCandidates(metas, a.BootID())
	if len(c) == 0 {
		_ = os.Remove(a.L.PendingFile())
		return ""
	}
	id := c[len(c)-1]
	if fs.ReadPointer(a.L.PendingFile()) != id {
		_ = fs.WriteAtomic(a.L.PendingFile(), []byte(id+"\n"))
	}
	return id
}

// NewSnapshotID returns a sortable id for now.
func NewSnapshotID(t time.Time) string { return t.UTC().Format("20060102T150405.000Z") }

// canon resolves symlinks in socket paths (/tmp → /private/tmp on macOS).
func canon(p string) string {
	if p == "" {
		return p
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	d, f := filepath.Split(p)
	if r, err := filepath.EvalSymlinks(d); err == nil {
		return filepath.Join(r, f)
	}
	return p
}

// NewWith builds an app from explicit parts (tests).
func NewWith(l fs.Layout, cfg policy.Config, p platform.Bundle, bin string) *App {
	a := &App{L: l, Cfg: cfg, P: p, Out: os.Stdout, Err: os.Stderr, Now: time.Now, Bin: bin, Tmux: tmux.New()}
	a.Tmux.IsSecretName = func(n string) bool { return resume.SecretName(n, a.Cfg.SecretNamePatterns) }
	a.Tmux.LooksSecret = resume.LooksSecret
	a.store = &fs.Store{L: l, Keep: cfg.KeepSnapshots}
	a.Log = llog.New(l.LogFile(), io.Discard, llog.Level())
	return a
}
