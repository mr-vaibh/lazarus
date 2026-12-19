//go:build darwin

package app

import (
	"os"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// newTerminal picks the terminal adapter (§9.8): the configured one, or iTerm2 if installed.
// It returns the adapter, its scrollback reader and the socket path whose appearance means
// the terminal started.
func (a *App) newTerminal() (ports.Terminal, ports.ScrollReader, string) {
	if a.TermOverride != nil {
		return a.TermOverride()
	}
	switch a.Cfg.Terminal {
	case "none", "kitty", "wezterm":
		return a.newOtherTerminal(a.Cfg.Terminal)
	case "auto":
		if _, err := os.Stat("/Applications/iTerm.app"); err != nil {
			return a.newOtherTerminal("auto")
		}
	}
	sock := os.Getenv("LAZARUS_ITERM2_SOCKET")
	if sock == "" {
		sock = iterm2.DefaultSocketPath()
	}
	t := iterm2.New(iterm2.Options{SocketPath: sock, Logger: a.Log})
	return t, t, sock
}
