// Package bash is the bash shell adapter. Full capture needs bash >= 4.4; aliases and
// functions are not captured in bash (it has no fork-free way to list them each prompt).
package bash

import (
	_ "embed" // init.bash
	"sort"
	"strings"

	"github.com/mr-vaibh/lazarus/internal/adapters/shell/shellstate"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

//go:embed init.bash
var initScript string

// Shell implements ports.Shell and restore.ShellScripter for bash.
type Shell struct {
	Bin            string
	StateDir       string
	SecretPatterns []string
	PendingCheck   bool
}

// Name returns "bash".
func (Shell) Name() string { return "bash" }

// InitScript returns the static snippet evaluated once at shell start.
func (s Shell) InitScript() string {
	var pats []string
	for _, p := range s.SecretPatterns {
		pats = append(pats, restore.Quote(strings.ToUpper(p)))
	}
	pending := ""
	if s.PendingCheck {
		pending = `[[ -e $_lz_st/pending && -z $TMUX && -z $_lz_restore ]] && "$_lz_bin" offer-restore`
	}
	return strings.NewReplacer("@BIN@", restore.Quote(s.Bin), "@STATE@", restore.Quote(s.StateDir),
		"@SECPAT@", strings.Join(pats, " "), "@PENDING@", pending).Replace(initScript)
}

// ParseState parses state/shell/<uuid>.env.
func (Shell) ParseState(b []byte) (model.ShellState, error) { return shellstate.Parse(b) }

// RestoreCommands returns the lines sourced at shell start.
func (s Shell) RestoreCommands(st model.ShellState) []string {
	var out []string
	if st.Cwd != "" {
		out = append(out, "builtin cd -- "+shellstate.AnsiQuote(st.Cwd)+" 2>/dev/null")
	}
	for i := len(st.DirStack) - 1; i >= 0; i-- {
		out = append(out, "builtin pushd -n -- "+shellstate.AnsiQuote(st.DirStack[i])+" >/dev/null 2>&1")
	}
	keys := make([]string, 0, len(st.Env))
	for k := range st.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if shellstate.ValidName(k, false) {
			out = append(out, "export "+k+"="+shellstate.AnsiQuote(st.Env[k]))
		}
	}
	for _, k := range st.Unset {
		out = append(out, "unset "+k)
	}
	if len(st.SecretVars) > 0 && st.PaneUUID != "" {
		out = append(out, "eval \"$("+restore.Quote(s.Bin)+" secret env "+restore.Quote(st.PaneUUID)+")\"")
	}
	for _, k := range sortedKeys(st.Aliases) {
		if shellstate.ValidName(k, true) {
			out = append(out, "alias -- "+shellstate.AnsiQuote(k+"="+st.Aliases[k]))
		}
	}
	return out
}

// ReadyLine: bash cannot pre-fill the command line; the command goes into history (press ↑ then Enter).
func (Shell) ReadyLine(cmd string) string {
	return "history -s -- " + shellstate.AnsiQuote(cmd) + "; printf '%s\\n' 'Lazarus: press ↑ then Enter to run it.'"
}

// Banner prints a highlighted message.
func (Shell) Banner(msg string) string {
	return "printf '\\033[1;33m%s\\033[0m\\n' " + shellstate.AnsiQuote(msg)
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
