//go:build darwin

package platform

import (
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/platform/darwin"
)

// New returns the macOS adapters.
func New() Bundle {
	kc := darwin.Keychain{Service: "lazarus"}
	return Bundle{
		OS: "darwin", Procs: darwin.Procs{}, Cloner: darwin.Cloner{}, Power: darwin.NotifyPower{}, Secrets: kc,
		SecretList: kc.List, Watch: darwin.FSWatch{},
		Service: func(bin string, env map[string]string) ports.Service {
			return darwin.Launchd{Bin: bin, Env: env}
		},
		Notify: darwin.Notifier{}, System: darwin.System{}, SleepConfig: darwin.SleepConfig,
	}
}
