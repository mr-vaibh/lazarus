package resume

import (
	"strings"
)

// secretHints are cheap substring checks that gate the regex pass in MaskText.
var secretHints = []string{"sk-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xox", "AKIA", "ASIA", "AIza", "eyJ",
	"PRIVATE KEY", "assword", "ecret", "oken", "pi_key", "pi-key", "PI_KEY", "API-KEY"}

// MaskText masks secret-looking strings in large text (scrollback) cheaply: the regexes only run
// when a hint substring or a long token-shaped run is present.
func MaskText(s string) string {
	hit := false
	for _, h := range secretHints {
		if strings.Contains(s, h) {
			hit = true
			break
		}
	}
	if !hit && !hasLongToken(s) {
		return s
	}
	return MaskSecrets(s)
}

// hasLongToken reports whether s contains a run of ≥ 32 token characters (one linear scan).
func hasLongToken(s string) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '_' || c == '-' || c == '=' {
			run++
			if run >= 32 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// MaskArgv masks secret-looking arguments.
func MaskArgv(argv []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = MaskText(a)
	}
	return out
}
