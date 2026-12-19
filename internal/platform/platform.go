// Package platform chooses the OS adapters in one place (select_darwin.go / select_linux.go).
package platform

import (
	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// Bundle holds every OS adapter.
type Bundle struct {
	OS      string
	Procs   ports.Procs
	Cloner  ports.Cloner
	Power   ports.Power
	Secrets ports.Secrets
	// SecretList lists secret keys with a prefix (for cleanup / purge).
	SecretList func(prefix string) ([]string, error)
	Watch      ports.FSWatch
	// Service builds the background service for a binary path and environment.
	Service func(bin string, env map[string]string) ports.Service
	Notify  ports.Notifier
	System  ports.System
	// SleepConfig describes hibernation/standby settings (read only), for doctor and Layer 0.
	SleepConfig func() (map[string]string, error)
}
