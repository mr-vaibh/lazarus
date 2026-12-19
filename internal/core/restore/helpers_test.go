package restore

import (
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/agent/claudecode"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
)

func TestMain(m *testing.M) {
	time.Local = time.UTC // briefings format local times; keep output deterministic
	os.Exit(m.Run())
}

var (
	testNow   = time.Date(2026, 12, 19, 10, 5, 0, 0, time.UTC)
	testCrash = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
)

// fakeShell is a deterministic ShellScripter.
type fakeShell struct{}

func (fakeShell) Name() string { return "zsh" }
func (fakeShell) RestoreCommands(s model.ShellState) []string {
	var out []string
	if s.Cwd != "" {
		out = append(out, "cd -- "+Quote(s.Cwd))
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, "export "+k+"="+Quote(s.Env[k]))
	}
	return out
}
func (fakeShell) ReadyLine(cmd string) string { return "print -z -- " + Quote(cmd) }
func (fakeShell) Banner(msg string) string    { return "echo " + Quote(msg) }

// fakeWorld is a filesystem made of a few known dirs and files.
type fakeWorld struct{ dirs, files map[string]bool }

func newWorld(dirs ...string) *fakeWorld {
	w := &fakeWorld{dirs: map[string]bool{"/": true}, files: map[string]bool{}}
	for _, d := range dirs {
		w.dirs[d] = true
	}
	return w
}
func (w *fakeWorld) DirExists(p string) bool  { return w.dirs[p] }
func (w *fakeWorld) FileExists(p string) bool { return w.files[p] }

func testOpts() Options {
	return Options{Now: testNow, CrashTime: testCrash, Config: policy.Defaults(), Bin: "/usr/local/bin/lazarus",
		RestoreDir: "/state/restore", VimDir: "/state/vim", Shells: map[string]ShellScripter{"zsh": fakeShell{}, "bash": fakeShell{}},
		DefaultShell: "zsh", TerminalName: "iterm2", Agent: claudecode.Adapter{}, Transcripts: map[string]bool{}}
}

func argvs(mp MuxPlan) []string {
	var out []string
	for _, a := range mp.Actions {
		out = append(out, strings.Join(a.Argv, " "))
	}
	return out
}

func hasLine(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func indexOf(lines []string, sub string) int {
	for i, l := range lines {
		if strings.Contains(l, sub) {
			return i
		}
	}
	return -1
}

func findAction(mp MuxPlan, sub string) *MuxAction {
	for i, a := range mp.Actions {
		if strings.Contains(strings.Join(a.Argv, " "), sub) {
			return &mp.Actions[i]
		}
	}
	return nil
}

func launchFor(p *Plan, uuid string) *Launch {
	for i := range p.Launches {
		if p.Launches[i].PaneUUID == uuid {
			return &p.Launches[i]
		}
	}
	return nil
}

func pane(id string, idx int, uuid, cwd string) model.MuxPane {
	return model.MuxPane{ID: id, Index: idx, PaneUUID: uuid, Cwd: cwd}
}

func win(id string, idx int, name string, panes ...model.MuxPane) model.MuxWindow {
	return model.MuxWindow{ID: id, Index: idx, Name: name, AutomaticRename: true, Layout: "c0de,120x40,0,0,1", Panes: panes}
}
