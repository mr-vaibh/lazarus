//go:build linux

package app

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/kitty"
	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/wezterm"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/platform/linux"
)

// newTerminal picks the terminal adapter (§9.8, §13.2): the configured one, or for "auto"
// kitty if a remote-control socket is configured or known, else WezTerm if a GUI instance
// is running, else none (tmux-only mode). It returns the adapter, its scrollback reader and
// the path whose changes mean the terminal (re)started: kitty's socket (or the directory
// kitty creates its per-pid sockets in), or WezTerm's socket directory.
func (a *App) newTerminal() (ports.Terminal, ports.ScrollReader, string) {
	if a.TermOverride != nil {
		return a.TermOverride()
	}
	return a.newOtherTerminal(a.Cfg.Terminal)
}

func (a *App) newOtherTerminal(name string) (ports.Terminal, ports.ScrollReader, string) {
	switch name {
	case "kitty":
		return a.newKitty(true)
	case "wezterm":
		return a.newWezTerm(true)
	case "auto", "":
		if t, s, p := a.newKitty(false); t != nil {
			return t, s, p
		}
		if t, s, p := a.newWezTerm(false); t != nil {
			return t, s, p
		}
	}
	return nil, nil, "" // none / iterm2 / nothing found: tmux-only mode
}

// kittyListenOn returns the kitty address from the environment ($LAZARUS_KITTY_SOCKET,
// $KITTY_LISTEN_ON).
func kittyListenOn() string {
	for _, k := range []string{"LAZARUS_KITTY_SOCKET", "KITTY_LISTEN_ON"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// kittyFromProcs finds KITTY_LISTEN_ON in the environment of our own running processes
// (kitty exports it to every shell it starts). Only used when nothing else is known.
func kittyFromProcs() []string {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := os.Getuid()
	seen := map[string]bool{}
	var out []string
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if st, err := os.Stat(filepath.Join("/proc", e.Name())); err != nil || !ownedBy(st, uid) {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ")) // #nosec G304 -- procfs
		if err != nil {
			continue
		}
		for _, kv := range bytes.Split(b, []byte{0}) {
			if v, ok := bytes.CutPrefix(kv, []byte("KITTY_LISTEN_ON=")); ok && len(v) > 0 && !seen[string(v)] {
				seen[string(v)] = true
				out = append(out, string(v))
			}
		}
	}
	return out
}

func (a *App) newKitty(force bool) (ports.Terminal, ports.ScrollReader, string) {
	env := kittyListenOn()
	conf := kitty.ListenOnFromConfig(filepath.Join(kitty.ConfigDir(), "kitty.conf"))
	if !force && env == "" && conf == "" && len(kittyFromProcs()) == 0 {
		return nil, nil, ""
	}
	t := kitty.New(kitty.Options{
		Addr: env,
		Discover: func() []string {
			return append(kitty.Candidates(conf), kittyFromProcs()...)
		},
		TTYOf:  linux.TTYOf,
		Logger: a.Log,
	})
	watch := kitty.SocketPath(env)
	if watch == "" {
		watch = kitty.WatchPath(conf)
	}
	return t, t, watch
}

func (a *App) newWezTerm(force bool) (ports.Terminal, ports.ScrollReader, string) {
	bin, err := exec.LookPath("wezterm")
	if err != nil && !force {
		return nil, nil, ""
	}
	if bin == "" {
		bin = "wezterm"
	}
	dir := wezterm.SocketDir()
	if !force && os.Getenv("WEZTERM_UNIX_SOCKET") == "" && len(wezterm.GUISockets(dir)) == 0 {
		return nil, nil, ""
	}
	t := wezterm.New(wezterm.Options{Bin: bin, SocketDir: dir, Logger: a.Log})
	return t, t, dir
}

func ownedBy(fi os.FileInfo, uid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}
