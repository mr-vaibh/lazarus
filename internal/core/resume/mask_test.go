package resume

import (
	"strings"
	"testing"
)

func TestMaskTextAndArgv(t *testing.T) {
	sec := fake("ghp_", 36)
	big := strings.Repeat("ordinary scrollback line with words\n", 200)
	if MaskText(big) != big {
		t.Fatal("plain text changed")
	}
	if got := MaskText(big + "token " + sec + "\n"); strings.Contains(got, sec) {
		t.Fatal("hinted secret kept")
	}
	ent := fake("", 40) // no hint substring, only a long token
	if got := MaskText("x " + ent); strings.Contains(got, ent) {
		t.Fatal("long token kept")
	}
	if hasLongToken(strings.Repeat("a", 31)) || !hasLongToken(strings.Repeat("a", 32)) {
		t.Fatal("hasLongToken")
	}
	got := MaskArgv([]string{"curl", "-H", "Authorization: Bearer " + sec, "https://x"})
	if len(got) != 4 || strings.Contains(strings.Join(got, " "), sec) || got[0] != "curl" || got[3] != "https://x" {
		t.Fatalf("%q", got)
	}
	// MaskText and MaskSecrets agree
	for _, s := range []string{"a " + fake("sk-ant-api03-", 40), "password=hunter2hunter2", "/usr/local/bin/x", sec} {
		if MaskText(s) != MaskSecrets(s) {
			t.Errorf("%q: MaskText %q != MaskSecrets %q", s, MaskText(s), MaskSecrets(s))
		}
	}
}
