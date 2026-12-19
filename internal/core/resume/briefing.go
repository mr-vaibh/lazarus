package resume

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// DefaultTemplate is the built-in briefing (§11.A). <config dir>/continue-prompt.md overrides it.
const DefaultTemplate = `The machine lost power at {crash_time} while you were working; this session was just restored (it's now {now}).
Your last request was: "{last_prompt_excerpt}".
Interrupted mid-action: {in_flight_tools}. They may not have finished — check their results before relying on them.
Subagents that were running and were killed: {in_flight_subagents}. Re-run any you still need.
Background processes you started that are now dead: {bg_processes}. Restart any you still need.
Files that may be half-written: {journal_flags} (recover with ` + "`lazarus recover <file>`" + `).
Leftover git locks removed: {locks}.
First check ` + "`git status`" + ` and the files above, then continue the task from where you left off.
If something important is unclear, stop and ask me instead of guessing.`

// BriefingInput is everything a briefing can mention.
type BriefingInput struct {
	CrashTime  time.Time
	Now        time.Time
	Activity   *model.Activity
	Background []model.Process
	FileFlags  []string
	LocksFound []string
}

// Render fills the template. Every placeholder falls back to "none".
func Render(tmpl string, in BriefingInput) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = DefaultTemplate
	}
	none := func(xs []string) string {
		if len(xs) == 0 {
			return "none"
		}
		return strings.Join(xs, "; ")
	}
	var tools, subs []string
	prompt := ""
	if a := in.Activity; a != nil {
		prompt = a.PromptExcerpt
		tools = describeCalls(a.InFlightTools)
		subs = describeCalls(a.InFlightSubagents)
	}
	if prompt == "" {
		prompt = "(not recorded)"
	}
	var bg []string
	for _, p := range in.Background {
		s := []rune(MaskSecrets(strings.Join(p.Argv, " "))) // mask before cutting a secret in half
		if len(s) > 160 {
			s = append(s[:160], '…')
		}
		line := string(s)
		if p.Cwd != "" {
			line += " (in " + p.Cwd + ")"
		}
		bg = append(bg, line)
	}
	// The briefing becomes a command-line argument and part of the transcript: never let a
	// secret through (§14), even from argv of background processes or an unmasked record.
	r := strings.NewReplacer(
		"{crash_time}", fmtTime(in.CrashTime),
		"{now}", fmtTime(in.Now),
		"{last_prompt_excerpt}", strings.ReplaceAll(MaskSecrets(prompt), "\"", "'"),
		"{in_flight_tools}", MaskSecrets(none(tools)),
		"{in_flight_subagents}", MaskSecrets(none(subs)),
		"{bg_processes}", MaskSecrets(none(bg)),
		"{journal_flags}", none(in.FileFlags),
		"{locks}", none(in.LocksFound),
	)
	return r.Replace(tmpl)
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "an unknown time"
	}
	return t.Local().Format("2006-01-02 15:04:05 MST")
}

func describeCalls(m map[string]model.ToolCall) []string {
	calls := make([]model.ToolCall, 0, len(m))
	for _, c := range m {
		calls = append(calls, c)
	}
	sort.Slice(calls, func(i, j int) bool {
		if !calls[i].StartedAt.Equal(calls[j].StartedAt) {
			return calls[i].StartedAt.Before(calls[j].StartedAt)
		}
		return calls[i].ID < calls[j].ID
	})
	var out []string
	for _, c := range calls {
		s := c.Name
		if c.Summary != "" {
			s += " (" + c.Summary + ")"
		}
		out = append(out, s)
	}
	return out
}

// ShouldContinue reports whether a session's activity at crash time calls for auto-continue (§11.A).
func ShouldContinue(a *model.Activity) bool {
	return a != nil && (a.State == model.StateWorking || a.State == model.StateWaitingForMe)
}

var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`xox[abposr]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`(?:AKIA|ASIA)[A-Z0-9]{16}`),
	regexp.MustCompile(`AIza[0-9A-Za-z_\-]{30,}`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key)\s*[=:]\s*\S{6,}`),
}

var tokenRe = regexp.MustCompile(`[A-Za-z0-9+/_\-=]{32,}`)

// MaskSecrets replaces secret-looking strings with [REDACTED].
func MaskSecrets(s string) string {
	for _, re := range secretRes {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	return tokenRe.ReplaceAllStringFunc(s, func(t string) string {
		if looksRandom(t) {
			return "[REDACTED]"
		}
		return t
	})
}

// LooksSecret reports whether s contains a secret-looking string.
func LooksSecret(s string) bool { return MaskSecrets(s) != s }

// looksRandom is a cheap high-entropy test: mixed classes and many distinct characters.
func looksRandom(t string) bool {
	var lower, upper, digit int
	seen := map[rune]bool{}
	for _, r := range t {
		seen[r] = true
		switch {
		case r >= 'a' && r <= 'z':
			lower++
		case r >= 'A' && r <= 'Z':
			upper++
		case r >= '0' && r <= '9':
			digit++
		}
	}
	classes := 0
	for _, n := range []int{lower, upper, digit} {
		if n > 0 {
			classes++
		}
	}
	if strings.HasPrefix(t, "/") || strings.Count(t, "/") > 2 {
		return false // paths
	}
	return classes >= 2 && len(seen) >= 16 && digit > 0
}

// Excerpt masks and truncates a prompt to n runes.
func Excerpt(s string, n int) string {
	s = MaskSecrets(s)
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// SecretName reports whether a variable name matches any of the glob patterns (case-insensitive).
func SecretName(name string, patterns []string) bool {
	up := strings.ToUpper(name)
	for _, p := range patterns {
		if ok, _ := matchGlobUpper(strings.ToUpper(p), up); ok {
			return true
		}
	}
	return false
}

func matchGlobUpper(p, s string) (bool, error) {
	ok := globAny(p, s)
	return ok, nil
}

// DescribeTool builds a short input summary for a tool call (no file contents).
func DescribeTool(name string, input map[string]any) (summary, file string) {
	str := func(k string) string {
		if v, ok := input[k].(string); ok {
			return v
		}
		return ""
	}
	file = str("file_path")
	if file == "" {
		file = str("notebook_path")
	}
	switch {
	case file != "":
		summary = file
	case str("command") != "":
		summary = str("command")
	case str("description") != "":
		summary = str("description")
	case str("pattern") != "":
		summary = str("pattern")
	case str("url") != "":
		summary = str("url")
	case str("prompt") != "":
		summary = str("prompt")
	}
	summary = strings.ReplaceAll(summary, "\n", " ")
	summary = Excerpt(summary, 120)
	if summary == "" {
		summary = fmt.Sprintf("%d input fields", len(input))
	}
	return summary, file
}
