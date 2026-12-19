package fs

import (
	"os"
	"path/filepath"
	"runtime"
)

// Layout is where every Lazarus file lives. Config holds config.toml, continue-prompt.md
// and tmux.conf; State holds everything else (§14).
type Layout struct {
	ConfigDir string
	StateDir  string
}

// DefaultLayout returns the layout for this OS. LAZARUS_HOME, if set, puts everything in one directory.
// macOS: ~/.lazarus. Linux: $XDG_CONFIG_HOME/lazarus and $XDG_STATE_HOME/lazarus.
func DefaultLayout() Layout {
	if h := os.Getenv("LAZARUS_HOME"); h != "" {
		return Layout{ConfigDir: h, StateDir: h}
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "linux" {
		cfg := os.Getenv("XDG_CONFIG_HOME")
		if cfg == "" {
			cfg = filepath.Join(home, ".config")
		}
		st := os.Getenv("XDG_STATE_HOME")
		if st == "" {
			st = filepath.Join(home, ".local", "state")
		}
		return Layout{ConfigDir: filepath.Join(cfg, "lazarus"), StateDir: filepath.Join(st, "lazarus")}
	}
	d := filepath.Join(home, ".lazarus")
	return Layout{ConfigDir: d, StateDir: d}
}

// Path helpers. All are plain joins; nothing here touches the disk.
func (l Layout) ConfigFile() string     { return filepath.Join(l.ConfigDir, "config.toml") }
func (l Layout) PromptTemplate() string { return filepath.Join(l.ConfigDir, "continue-prompt.md") }
func (l Layout) TmuxConf() string       { return filepath.Join(l.ConfigDir, "tmux.conf") }
func (l Layout) PanesDir() string       { return filepath.Join(l.StateDir, "state", "panes") }
func (l Layout) ShellDir() string       { return filepath.Join(l.StateDir, "state", "shell") }
func (l Layout) HistoryDir() string     { return filepath.Join(l.StateDir, "state", "history") }
func (l Layout) VimDir() string         { return filepath.Join(l.StateDir, "state", "vim") }
func (l Layout) RestoreDir() string     { return filepath.Join(l.StateDir, "state", "restore") }
func (l Layout) DirtyDir() string       { return filepath.Join(l.StateDir, "state", "dirty") }
func (l Layout) SnapshotsDir() string   { return filepath.Join(l.StateDir, "snapshots") }
func (l Layout) BlobsDir() string       { return filepath.Join(l.StateDir, "snapshots", "blobs") }
func (l Layout) ScrollDir() string      { return filepath.Join(l.StateDir, "snapshots", "scroll") }
func (l Layout) LatestFile() string     { return filepath.Join(l.StateDir, "latest") }
func (l Layout) PendingFile() string    { return filepath.Join(l.StateDir, "pending") }
func (l Layout) JournalDir() string     { return filepath.Join(l.StateDir, "journal") }
func (l Layout) RunsDir() string        { return filepath.Join(l.StateDir, "runs") }
func (l Layout) RestoreLogDir() string  { return filepath.Join(l.StateDir, "restore-log") }
func (l Layout) LogFile() string        { return filepath.Join(l.StateDir, "lazarus.log") }
func (l Layout) BackupsDir() string     { return filepath.Join(l.StateDir, "backups") }
func (l Layout) DaemonLock() string     { return filepath.Join(l.StateDir, "daemon.lock") }
func (l Layout) RestoreLock() string    { return filepath.Join(l.StateDir, "restore.lock") }
func (l Layout) PausedFile() string     { return filepath.Join(l.StateDir, "paused") }
func (l Layout) HoldFile() string       { return filepath.Join(l.StateDir, "hold") }
func (l Layout) StatusFile() string     { return filepath.Join(l.StateDir, "status.json") }
func (l Layout) LastRestoreFile() string {
	return filepath.Join(l.StateDir, "last-restore.json")
}

// PaneFile is state/panes/<uuid>.json.
func (l Layout) PaneFile(uuid string) string { return filepath.Join(l.PanesDir(), uuid+".json") }

// ShellFile is state/shell/<uuid>.env.
func (l Layout) ShellFile(uuid string) string { return filepath.Join(l.ShellDir(), uuid+".env") }

// HistoryFile is state/history/<uuid>.
func (l Layout) HistoryFile(uuid string) string { return filepath.Join(l.HistoryDir(), uuid) }

// EnsureDirs creates every state directory with 0700.
func (l Layout) EnsureDirs() error {
	for _, d := range []string{l.ConfigDir, l.StateDir, l.PanesDir(), l.ShellDir(), l.HistoryDir(), l.VimDir(),
		l.RestoreDir(), l.DirtyDir(), l.SnapshotsDir(), l.BlobsDir(), l.ScrollDir(), l.JournalDir(), l.RunsDir(),
		l.RestoreLogDir(), l.BackupsDir()} {
		if err := os.MkdirAll(d, DirPerm); err != nil {
			return err
		}
		_ = os.Chmod(d, DirPerm)
	}
	return nil
}
