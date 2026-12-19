// Package zsh is the zsh shell adapter: the init script and restore commands.
package zsh

import (
	_ "embed" // init.zsh
	"sort"
	"strings"

	"github.com/mr-vaibh/lazarus/internal/adapters/shell/shellstate"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

//go:embed init.zsh
var initScript string

// Shell implements ports.Shell and restore.ShellScripter for zsh.
type Shell struct {
	Bin            string   // absolute path of lazarus
	StateDir       string   // Lazarus state dir
	SecretPatterns []string // secret_name_patterns
	PendingCheck   bool     // tmux-only mode: offer restore at the first shell (§13.2)
}

// Name returns "zsh".
func (Shell) Name() string { return "zsh" }

// InitScript returns the static snippet evaluated once at shell start.
func (s Shell) InitScript() string {
	var pats []string
	for _, p := range s.SecretPatterns {
		pats = append(pats, shellstate.AnsiQuote(strings.ToUpper(p)))
	}
	pending := ""
	if s.PendingCheck {
		pending = "[[ -e $_lz_st/pending && -z $TMUX && -z $_lz_restore ]] && $_lz_bin offer-restore"
	}
	r := strings.NewReplacer("@BIN@", restore.Quote(s.Bin), "@STATE@", restore.Quote(s.StateDir),
		"@SECPAT@", strings.Join(pats, " "), "@PENDING@", pending)
	return r.Replace(initScript)
}

// ParseState parses state/shell/<uuid>.env.
func (Shell) ParseState(b []byte) (model.ShellState, error) { return shellstate.Parse(b) }

// RestoreCommands returns the lines sourced at shell start to bring the shell state back
// (§10.4 step 3): cd, environment, secrets, aliases, functions, directory stack.
// History is read by the init script itself at the first prompt.
func (s Shell) RestoreCommands(st model.ShellState) []string {
	var out []string
	if len(st.DirStack) > 0 {
		var q []string
		for _, d := range st.DirStack {
			q = append(q, shellstate.AnsiQuote(d))
		}
		out = append(out, "dirstack=("+strings.Join(q, " ")+")")
	}
	if st.Cwd != "" {
		out = append(out, "builtin cd -q -- "+shellstate.AnsiQuote(st.Cwd)+" 2>/dev/null")
	}
	for _, k := range sortedKeys(st.Env) {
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
	for _, k := range sortedKeys(st.Functions) {
		if shellstate.ValidName(k, true) {
			out = append(out, "functions["+k+"]="+shellstate.AnsiQuote(st.Functions[k]))
		}
	}
	return out
}

// ReadyLine puts cmd on the command line (press Enter to run).
func (Shell) ReadyLine(cmd string) string { return "print -z -- " + shellstate.AnsiQuote(cmd) }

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
