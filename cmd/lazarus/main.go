// Command lazarus brings the terminal back after a hard power-off.
//
// main handles the hook fast paths (`hook claude <event>`, `notify tmux <socket>`) before any
// other initialisation so they stay under the 10 ms budget (§8.3).
package main

import (
	"os"
	"time"

	"github.com/mr-vaibh/lazarus/internal/app"
	"github.com/mr-vaibh/lazarus/internal/hook"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

var (
	version = "dev"
	commit  = "none"
)

func main() {
	args := os.Args[1:]
	if len(args) >= 2 && args[0] == "hook" && args[1] == "claude" {
		ev := ""
		if len(args) >= 3 {
			ev = args[2]
		}
		_ = hook.Claude(ev, os.Stdin, hookDeps())
		os.Exit(0) // never block or fail Claude
	}
	if len(args) >= 2 && args[0] == "notify" && args[1] == "tmux" {
		sock := ""
		if len(args) >= 3 {
			sock = args[2]
		}
		_ = hook.NotifyTmux(fs.DefaultLayout(), sock)
		os.Exit(0)
	}
	app.Version, app.Commit = version, commit
	os.Exit(app.Run(args))
}

func hookDeps() hook.Deps {
	return hook.Deps{
		Layout: fs.DefaultLayout(), Getenv: os.Getenv, Argv: procArgv, Clone: clone, Now: time.Now,
		MaxFileB: 50 << 20, Parent: procParent, Alive: procAlive,
	}
}
