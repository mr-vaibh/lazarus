package resume

import (
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Fake secrets are assembled at runtime so no secret-shaped literal sits in the source.
func fake(prefix string, n int) string {
	const alphabet = "aB3dE5fG7hJ9kLmN2pQ4rS6tU8vW0xYz"
	var b strings.Builder
	b.WriteString(prefix)
	for i := 0; i < n; i++ {
		b.WriteByte(alphabet[(i*7+3)%len(alphabet)])
	}
	return b.String()
}

func TestMaskSecretsKinds(t *testing.T) {
	secrets := map[string]string{
		"anthropic":  fake("sk-ant-api03-", 40),
		"openai":     fake("sk-proj-", 40),
		"ghp":        fake("ghp_", 36),
		"gho":        fake("gho_", 36),
		"github_pat": fake("github_pat_", 60),
		"slack":      "xoxb-" + fake("", 12) + "-" + fake("", 24),
		"aws":        "AKIA" + strings.ToUpper(fake("", 16)),
		"aws-sts":    "ASIA" + strings.ToUpper(fake("", 16)),
		"google":     fake("AIza", 35),
		"jwt":        "eyJ" + fake("", 20) + "." + fake("", 30) + "." + fake("", 25),
		"entropy":    fake("", 40),
		"assign":     "password=" + "hunter2hunter2",
		"pem":        "-----BEGIN RSA PRIVATE KEY-----",
	}
	for name, sec := range secrets {
		in := "please use " + sec + " for the request"
		out := MaskSecrets(in)
		if strings.Contains(out, sec) {
			t.Errorf("%s: not masked: %q", name, out)
		}
		if !strings.Contains(out, "[REDACTED]") || !strings.HasPrefix(out, "please use ") {
			t.Errorf("%s: unexpected output %q", name, out)
		}
		if !LooksSecret(in) {
			t.Errorf("%s: LooksSecret false", name)
		}
	}
}

func TestMaskSecretsKeepsOrdinaryText(t *testing.T) {
	ordinary := []string{
		"fix the failing test in internal/core/restore/plan_test.go",
		"/Users/vaibhav.shukla/Developer/lazarus/internal/adapters/terminal/iterm2/adapter.go",
		"./node_modules/.bin/some-really-long-package-name-here",
		"refactor TestPlanTmuxFreshServerWithGroupedSessions please",
		"internationalization_and_localization_configuration",
		"use the sk- prefix but not a key",
		"https://github.com/mr-vaibh/lazarus/blob/main/docs/research/claude-code.md",
		"the password field is required",
		"ask about xoxb tokens",
	}
	for _, s := range ordinary {
		if got := MaskSecrets(s); got != s {
			t.Errorf("masked ordinary text: %q → %q", s, got)
		}
		if LooksSecret(s) {
			t.Errorf("LooksSecret(%q)", s)
		}
	}
}

func TestExcerpt(t *testing.T) {
	if got := Excerpt("héllo wörld", 5); got != "héllo…" {
		t.Fatalf("got %q", got)
	}
	if got := Excerpt("short", 500); got != "short" {
		t.Fatalf("got %q", got)
	}
	sec := fake("ghp_", 36)
	if got := Excerpt("token "+sec, 500); strings.Contains(got, sec) {
		t.Fatal("excerpt leaks secret")
	}
	// Masking happens before truncation: a secret cut in half must not leak a prefix.
	if got := Excerpt(sec, 10); strings.Contains(got, sec[:10]) {
		t.Fatalf("truncated secret leaked: %q", got)
	}
}

func TestRenderDefault(t *testing.T) {
	crash := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	now := crash.Add(3 * time.Minute)
	a := &model.Activity{State: model.StateWorking, PromptExcerpt: `add "retry" logic`,
		InFlightTools: map[string]model.ToolCall{
			"t2": {ID: "t2", Name: "Bash", Summary: "go test ./...", StartedAt: crash.Add(-time.Second)},
			"t1": {ID: "t1", Name: "Edit", Summary: "/w/a.go", StartedAt: crash.Add(-2 * time.Second)},
			"t3": {ID: "t3", Name: "Read", StartedAt: crash.Add(-time.Second)},
		},
		InFlightSubagents: map[string]model.ToolCall{"a1": {ID: "a1", Name: "Agent", Summary: "explore the repo"}},
	}
	sec := fake("sk-ant-api03-", 40)
	out := Render("", BriefingInput{CrashTime: crash, Now: now, Activity: a,
		Background: []model.Process{{Argv: []string{"sh", "-c", "API_TOKEN=" + sec + " npm run dev"}, Cwd: "/w"},
			{Argv: []string{"sh", "-c", strings.Repeat("x", 300)}}},
		FileFlags: []string{"/w/a.go (empty)"}, LocksFound: []string{"/w/.git/index.lock"}})
	for _, want := range []string{
		"The machine lost power at " + crash.Local().Format("2006-01-02 15:04:05 MST"),
		`Your last request was: "add 'retry' logic".`,
		"Interrupted mid-action: Edit (/w/a.go); Bash (go test ./...); Read.",
		"Subagents that were running and were killed: Agent (explore the repo).",
		"(in /w)",
		"…",
		"Files that may be half-written: /w/a.go (empty)",
		"Leftover git locks removed: /w/.git/index.lock.",
		"`git status`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, sec) || strings.Contains(out, "{") {
		t.Errorf("secret or placeholder left:\n%s", out)
	}
}

func TestRenderNoneFallbacksAndCustomTemplate(t *testing.T) {
	out := Render("   ", BriefingInput{})
	for _, want := range []string{"at an unknown time", `"(not recorded)"`, "Interrupted mid-action: none.",
		"were killed: none.", "now dead: none.", "half-written: none", "removed: none."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	sec := fake("ghp_", 36)
	got := Render("{last_prompt_excerpt}|{in_flight_tools}", BriefingInput{Activity: &model.Activity{PromptExcerpt: "use " + sec}})
	if got != "use [REDACTED]|none" {
		t.Fatalf("custom template: %q", got)
	}
}

func TestShouldContinue(t *testing.T) {
	for st, want := range map[string]bool{model.StateWorking: true, model.StateWaitingForMe: true,
		model.StateIdle: false, model.StateEnded: false} {
		if ShouldContinue(&model.Activity{State: st}) != want {
			t.Errorf("%s", st)
		}
	}
	if ShouldContinue(nil) {
		t.Error("nil")
	}
}

func TestDescribeTool(t *testing.T) {
	cases := []struct {
		in       map[string]any
		sum, fil string
	}{
		{map[string]any{"file_path": "/w/a.go", "content": "SECRET CONTENT"}, "/w/a.go", "/w/a.go"},
		{map[string]any{"notebook_path": "/w/n.ipynb"}, "/w/n.ipynb", "/w/n.ipynb"},
		{map[string]any{"command": "go test\n./..."}, "go test ./...", ""},
		{map[string]any{"description": "explore", "prompt": "long"}, "explore", ""},
		{map[string]any{"pattern": "TODO"}, "TODO", ""},
		{map[string]any{"url": "https://x"}, "https://x", ""},
		{map[string]any{"prompt": "p"}, "p", ""},
		{map[string]any{"a": 1, "b": 2}, "2 input fields", ""},
		{map[string]any{"command": "curl -H 'x: " + fake("ghp_", 36) + "'"}, "curl -H 'x: [REDACTED]'", ""},
	}
	for _, tc := range cases {
		s, f := DescribeTool("X", tc.in)
		if s != tc.sum || f != tc.fil {
			t.Errorf("%v: got %q %q", tc.in, s, f)
		}
	}
	long := strings.Repeat("a ", 200)
	if s, _ := DescribeTool("Bash", map[string]any{"command": long}); len([]rune(s)) != 121 {
		t.Errorf("summary not truncated: %d", len([]rune(s)))
	}
}
