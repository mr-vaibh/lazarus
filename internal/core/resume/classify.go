// Package resume decides what carries on after a restore: the program classifier (§11.C),
// the activity → action rules (§11.A) and the briefing renderer.
package resume

import (
	"path"
	"strings"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Built-in patterns. Each pattern is space-separated tokens matched against the start of a
// simple command (argv[0] by base name); a token may list alternatives with "|" and use
// glob characters. A pattern starting with "~" matches any token anywhere in the command.
var builtinAutoRestart = []string{
	"npm|pnpm|yarn|bun run dev|start|watch|serve",
	"npm|pnpm|yarn|bun dev|start|watch|serve",
	"next dev", "vite", "nodemon", "cargo watch", "air", "uvicorn * --reload", "uvicorn --reload",
	"rails s|server", "bin/rails s|server", "docker compose up", "docker-compose up", "docker compose logs -f",
	"tail -f|-F", "tail * -f|-F", "watch", "htop", "btop", "top", "ssh", "mosh", "less", "man",
	"vim", "nvim", "vi", "nano", "emacs", "hx", "lazygit", "tig", "k9s",
	"tmux attach|a|at|attach-session", "tmux -CC attach|a", "go run *", "jest --watch", "vitest", "flutter run",
	"python -m http.server", "python3 -m http.server", "webpack serve|--watch", "tsc -w|--watch", "make watch|dev|serve",
}

var builtinNeverAuto = []string{
	"git push", "git * push", "npm|pnpm|yarn|cargo|gem|twine|poetry publish", "yarn npm publish",
	"vercel", "fly", "flyctl", "netlify deploy", "kubectl apply|delete|create|replace|patch|rollout|scale",
	"terraform apply|destroy|import", "tofu apply|destroy", "pulumi up|destroy", "helm", "helmfile",
	"rm", "rmdir", "sudo", "doas", "dd", "mkfs*", "shred", "git reset --hard", "git clean", "git rebase",
	"git commit", "git merge", "git tag", "gh release|pr", "aws", "gcloud", "az", "heroku", "eb deploy",
	"rails db:*", "bin/rails db:*", "rake db:*", "alembic upgrade|downgrade", "prisma migrate|db",
	"npx prisma migrate|db", "flyway", "liquibase", "dbmate", "knex migrate*", "sequelize db:*",
	"psql", "mysql", "mongosh", "redis-cli", "curl * -X|--request", "stripe", "docker push", "docker compose down",
	"~*migrat*", "~*deploy*", "~*publish*", "~*release*", "~*payment*", "~*charge*", "~*refund*",
}

// Classifier assigns a class to a command line.
type Classifier struct {
	auto, never []string
	all         bool
}

// NewClassifier builds a classifier from the built-in lists plus user patterns.
// mode "all" makes everything that is not never_auto restart automatically.
func NewClassifier(extraAuto, extraNever []string, mode string) *Classifier {
	return &Classifier{
		auto:  append(append([]string{}, builtinAutoRestart...), extraAuto...),
		never: append(append([]string{}, builtinNeverAuto...), extraNever...),
		all:   mode == "all",
	}
}

// Classify returns ClassNeverAuto, ClassAutoRestart or ClassReady for a shell command line.
// never_auto always wins, and is checked against every simple command in a pipeline or list.
func (c *Classifier) Classify(cmdline string) string {
	cmds := SplitSimple(cmdline)
	if len(cmds) == 0 {
		return model.ClassReady
	}
	if c.isNever(cmds, 0) {
		return model.ClassNeverAuto
	}
	if c.all {
		return model.ClassAutoRestart
	}
	// auto_restart when some command matches and every other one is harmless setup or a filter
	// (`cd web && npm run dev`, `npm run dev | tee log`).
	matched := false
	for _, words := range cmds {
		auto := false
		for _, p := range c.auto {
			if matchPattern(p, words) {
				auto = true
				break
			}
		}
		switch {
		case auto:
			matched = true
		case len(words) > 0 && harmless[words[0]]:
		default:
			return model.ClassReady
		}
	}
	if matched {
		return model.ClassAutoRestart
	}
	return model.ClassReady
}

// harmless commands may accompany an auto_restart command without changing its class.
var harmless = map[string]bool{"cd": true, "pushd": true, "export": true, "source": true, ".": true, "nvm": true,
	"conda": true, "workon": true, "set": true, "unset": true, "tee": true, "grep": true, "cat": true, "less": true,
	"true": true, "clear": true, "echo": true, "pyenv": true, "asdf": true}

// isNever checks every simple command, including scripts passed to `sh -c` / `bash -c`.
func (c *Classifier) isNever(cmds [][]string, depth int) bool {
	for _, words := range cmds {
		for _, p := range c.never {
			if matchPattern(p, words) {
				return true
			}
		}
		if depth < 4 {
			if script, ok := shellScript(words); ok && c.isNever(SplitSimple(script), depth+1) {
				return true
			}
		}
	}
	return false
}

// shellScript returns the script of `sh -c '<script>'` (also bash/zsh/dash, -lc, -ec, ...).
func shellScript(words []string) (string, bool) {
	if len(words) < 3 {
		return "", false
	}
	switch words[0] {
	case "sh", "bash", "zsh", "dash", "ksh", "fish":
	default:
		return "", false
	}
	for i := 1; i < len(words)-1; i++ {
		w := words[i]
		if !strings.HasPrefix(w, "-") || strings.HasPrefix(w, "--") {
			return "", false
		}
		if strings.ContainsRune(w[1:], 'c') {
			return words[i+1], true
		}
	}
	return "", false
}

// SplitSimple splits a command line into simple commands (on | && || ; &) and words,
// dropping leading VAR=value assignments and wrappers like env, nohup, time, npx, exec.
// It is a small tokenizer that understands quotes; it never evaluates anything.
func SplitSimple(line string) [][]string {
	var out [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	flushCmd := func() {
		flushWord()
		if w := stripPrefix(words); len(w) > 0 {
			out = append(out, w)
		}
		words = nil
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\'':
			inWord = true
			for i++; i < len(rs) && rs[i] != '\''; i++ {
				cur.WriteRune(rs[i])
			}
		case r == '"':
			inWord = true
			for i++; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' && i+1 < len(rs) {
					i++
				}
				cur.WriteRune(rs[i])
			}
		case r == '\\' && i+1 < len(rs):
			inWord = true
			i++
			cur.WriteRune(rs[i])
		case r == '|' || r == ';' || r == '&' || r == '\n' || r == '(' || r == ')':
			flushCmd()
		case r == ' ' || r == '\t':
			flushWord()
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	flushCmd()
	return out
}

func stripPrefix(w []string) []string {
	for len(w) > 0 {
		h := w[0]
		if i := strings.IndexByte(h, '='); i > 0 && !strings.ContainsAny(h[:i], "/-") {
			w = w[1:]
			continue
		}
		switch path.Base(h) {
		case "env", "nohup", "time", "command", "builtin", "exec", "noglob", "nice", "caffeinate":
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				f := w[0]
				w = w[1:]
				// options that take a separate value (`nice -n 10 cmd`, `env -u VAR cmd`)
				if (path.Base(h) == "nice" && f == "-n" || path.Base(h) == "env" && (f == "-u" || f == "-C" || f == "-S")) && len(w) > 0 {
					w = w[1:]
				}
			}
			continue
		case "npx", "bunx", "pnpx":
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") { // npx -y / --yes / --quiet
				f := w[0]
				w = w[1:]
				if (f == "-p" || f == "--package") && len(w) > 0 {
					w = w[1:]
				}
			}
			continue
		}
		break
	}
	if len(w) > 0 {
		w = append([]string{path.Base(w[0])}, w[1:]...)
		if w[0] == "bin" {
			w[0] = "bin/" + w[0]
		}
	}
	return w
}

func matchPattern(p string, words []string) bool {
	if strings.HasPrefix(p, "~") {
		g := p[1:]
		for _, w := range words {
			// path.Match's * never crosses '/', so also try the base name (`bash ./scripts/deploy.sh`).
			lw := strings.ToLower(w)
			if globAny(g, lw) || globAny(g, path.Base(lw)) {
				return true
			}
		}
		return false
	}
	toks := strings.Fields(p)
	if len(toks) == 0 || len(words) == 0 {
		return false
	}
	wi := 0
	for ti, t := range toks {
		if t == "*" {
			// skip any number of words until next token matches
			if ti == len(toks)-1 {
				return true
			}
			next := toks[ti+1]
			for wi < len(words) && !tokMatch(next, words[wi]) {
				wi++
			}
			continue
		}
		if wi >= len(words) || !tokMatch(t, words[wi]) {
			return false
		}
		wi++
	}
	return true
}

func tokMatch(t, w string) bool {
	for _, alt := range strings.Split(t, "|") {
		if alt == w || globAny(alt, w) {
			return true
		}
		// "bin/rails" style tokens also match a bare base name argv[0]
		if strings.Contains(alt, "/") && path.Base(alt) == w {
			return true
		}
	}
	return false
}

func globAny(g, s string) bool {
	ok, err := path.Match(g, s)
	return err == nil && ok
}

// Kind returns the program kind of a foreground job's argv (§7.4 step 2).
func Kind(argv []string) string {
	if len(argv) == 0 {
		return model.KindShell
	}
	base := path.Base(argv[0])
	if IsClaudeArgv(argv) {
		for _, a := range argv[1:] {
			if a == "-p" || a == "--print" {
				return model.KindHeadless
			}
		}
		return model.KindClaude
	}
	switch base {
	case "vim", "nvim", "vi":
		return model.KindEditor
	case "zsh", "bash", "sh", "fish", "dash", "-zsh", "-bash", "-sh", "login":
		// a shell running a script or -c command is a program, an interactive shell is not
		if len(argv) > 1 && (argv[1] == "-c" || !strings.HasPrefix(argv[1], "-")) {
			return model.KindProgram
		}
		return model.KindShell
	}
	return model.KindProgram
}

// isInterpreter reports whether base is a script interpreter that can run a `claude` wrapper.
func isInterpreter(base string) bool {
	switch base {
	case "node", "bun", "deno", "zsh", "bash", "sh", "dash", "python", "python3":
		return true
	}
	return false
}

// IsClaudeArgv reports whether argv runs Claude Code (native binary or node + cli.js).
func IsClaudeArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if path.Base(argv[0]) == "claude" {
		return true
	}
	if b := path.Base(argv[0]); isInterpreter(b) && len(argv) > 1 {
		return strings.Contains(argv[1], "claude-code") || path.Base(argv[1]) == "claude"
	}
	return false
}
