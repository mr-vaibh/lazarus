//go:build linux

package platform

import (
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/platform/linux"
)

// New returns the Linux adapters (pure Go, no cgo).
func New() Bundle {
	ss := linux.SecretService{App: "lazarus"}
	return Bundle{
		OS: "linux", Procs: linux.Procs{}, Cloner: linux.Cloner{}, Power: linux.Power{}, Secrets: ss,
		SecretList: ss.List, Watch: linux.FSWatch{},
		Service: func(bin string, env map[string]string) ports.Service {
			return linux.Systemd{Bin: bin, Env: env}
		},
		Notify: linux.Notifier{}, System: linux.System{}, SleepConfig: linux.SleepConfig,
	}
}
