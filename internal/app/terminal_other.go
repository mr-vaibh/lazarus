//go:build !linux

package app

import "github.com/mr-vaibh/lazarus/internal/core/ports"

// newOtherTerminal returns no terminal adapter (tmux-only mode) on platforms where the
// kitty/WezTerm adapters are not wired (see terminal_linux.go for Linux).
func (a *App) newOtherTerminal(name string) (ports.Terminal, ports.ScrollReader, string) {
	return nil, nil, ""
}
