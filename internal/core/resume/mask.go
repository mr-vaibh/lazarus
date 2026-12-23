package resume

import (
	"regexp"
	"strings"
)

// maskRules pair a cheap substring test with the regex it gates, so scrollback (hundreds of KB)
// only pays for the patterns whose prefix actually occurs.
var maskRules = []struct {
	hints []string
	re    *regexp.Regexp
}{
	{[]string{"sk-"}, secretRes[0]}, {[]string{"sk-ant-"}, secretRes[1]},
	{[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}, secretRes[2]}, {[]string{"github_pat_"}, secretRes[3]},
	{[]string{"xox"}, secretRes[4]}, {[]string{"AKIA", "ASIA"}, secretRes[5]}, {[]string{"AIza"}, secretRes[6]},
	{[]string{"eyJ"}, secretRes[7]}, {[]string{"PRIVATE KEY"}, secretRes[8]},
	// keyword=value: only when an assignment-looking keyword is present
	{[]string{"assword=", "assword:", "asswd=", "ecret=", "ecret:", "oken=", "oken:", "pi_key=", "pi-key=", "PI_KEY=", "piKey="}, secretRes[9]},
}

// MaskText masks secret-looking strings in large text (scrollback) cheaply.
func MaskText(s string) string {
	for _, r := range maskRules {
		for _, h := range r.hints {
			if strings.Contains(s, h) {
				s = r.re.ReplaceAllString(s, "[REDACTED]")
				break
			}
		}
	}
	if hasLongToken(s) {
		s = tokenRe.ReplaceAllStringFunc(s, func(t string) string {
			if looksRandom(t) {
				return "[REDACTED]"
			}
			return t
		})
	}
	return s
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
