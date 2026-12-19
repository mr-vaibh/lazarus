package shellstate

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

var tricky = []string{
	"", "plain", "a b", "it's", `dq "x"`, `back\slash`, "new\nline", "tab\there", "cr\rx", "bell\a", "esc\x1b[1m",
	"\x01\x7f", "héllo wörld", "日本語", "emoji 😀", "$HOME `cmd` $(x)", "trail\n", "\n", "'", `\`, "!bang", "a=b;c&d|e",
	"\xff\xfeinvalid", "mixed\xc3", "nul\x00byte",
}

func TestAnsiQuoteRoundTrip(t *testing.T) {
	for _, s := range tricky {
		q := AnsiQuote(s)
		if !strings.HasPrefix(q, "$'") || !strings.HasSuffix(q, "'") {
			t.Fatalf("%q → %q", s, q)
		}
		got, err := Unquote(q)
		if err != nil || got != s {
			t.Errorf("round trip %q → %q → %q (%v)", s, q, got, err)
		}
		if strings.ContainsAny(q, "\n\r\x00") {
			t.Errorf("raw control char in %q", q)
		}
	}
}

func TestUnquoteForms(t *testing.T) {
	cases := map[string]string{
		`$'a\nb'`:              "a\nb",
		`$'it\'s'`:             "it's",
		`$'\x41\x4a'`:          "AJ",
		`$'\x4'`:               "\x04",
		`$'\101\0'`:            "A\x00",
		`$'é\U0001F600'`:       "é😀",
		`$'\e[0m\E'`:           "\x1b[0m\x1b",
		`$'\a\b\f\v\t\r'`:      "\a\b\f\v\t\r",
		`$'\cA'`:               "\x01",
		`$'\"\?\\'`:            `"?\`,
		`$'\q'`:                `\q`,
		`$'\x'`:                "x",
		`$'\u'`:                "u",
		`'single $x'`:          "single $x",
		`"dq \"x\" \$y \\ \n"`: `dq "x" $y \ \n`,
		`plain\ word\'s`:       "plain word's",
		`a'b'"c"$'d'`:          "abcd",
		`trailing\`:            `trailing\`,
		`$'é'`:                 "é",
		``:                     "",
	}
	for in, want := range cases {
		got, err := Unquote(in)
		if err != nil || got != want {
			t.Errorf("Unquote(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{`$'abc`, `'abc`, `"abc`, `$'\`} {
		if _, err := Unquote(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

// Values encoded by the real shells, when they are installed.
func TestUnquoteRealShells(t *testing.T) {
	values := []string{"a b", "it's", "new\nline", "tab\tx", "héllo", "日本", `back\slash`, "esc\x1b", "$x`y`", "\x01ctl", "quote\"d"}
	for _, sh := range []struct{ bin, expr string }{
		{"zsh", `print -r -- ${(qqqq)v}`},
		{"bash", `printf '%q\n' "$v"`},
	} {
		if _, err := exec.LookPath(sh.bin); err != nil {
			t.Logf("%s not installed", sh.bin)
			continue
		}
		for _, v := range values {
			cmd := exec.Command(sh.bin, "-c", sh.expr)
			cmd.Env = []string{"v=" + v, "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8"}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: %v", sh.bin, err)
			}
			enc := strings.TrimSuffix(string(out), "\n")
			got, err := Unquote(enc)
			if err != nil || got != v {
				t.Errorf("%s encoded %q as %q, decoded %q (%v)", sh.bin, v, enc, got, err)
			}
		}
	}
}

func TestParse(t *testing.T) {
	in := strings.Join([]string{
		"v1",
		"shell zsh",
		"pid 4242",
		"cwd $'/Users/me/my repo'",
		"tty /dev/ttys003",
		"tmux $'/private/tmp/tmux-501/default,1,0'",
		"tmux_pane %3",
		"iterm w0t1p0:ABC",
		"kitty 3",
		"wezterm 7",
		"venv /w/.venv",
		"conda base",
		"nvm v20",
		"pyenv 3.12",
		"asdf nodejs",
		"dir /a",
		"dir $'/b c'",
		"env FOO $'x\\ny'",
		"env BAD-NAME x",
		"env 9START x",
		"env BROKEN $'unterminated",
		"alias ll $'ls -l'",
		"alias g.s $'git status'",
		"func greet $'echo hi\\n'",
		"unset OLDVAR",
		"unset bad;name",
		"secret GITHUB_TOKEN",
		"secret $(rm)",
		"unknownkey whatever",
		"closed",
		"",
	}, "\n")
	s, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if s.Shell != "zsh" || s.PID != 4242 || s.Cwd != "/Users/me/my repo" || s.TTY != "/dev/ttys003" || s.TmuxPane != "%3" ||
		s.Tmux != "/private/tmp/tmux-501/default,1,0" || s.ITermID != "w0t1p0:ABC" || s.KittyID != "3" || s.WeztermID != "7" ||
		s.Venv != "/w/.venv" || s.Conda != "base" || s.Nvm != "v20" || s.Pyenv != "3.12" || s.Asdf != "nodejs" || !s.Closed {
		t.Fatalf("%+v", s)
	}
	if !reflect.DeepEqual(s.DirStack, []string{"/a", "/b c"}) || !reflect.DeepEqual(s.Env, map[string]string{"FOO": "x\ny"}) ||
		s.Aliases["ll"] != "ls -l" || s.Aliases["g.s"] != "git status" || s.Functions["greet"] != "echo hi\n" ||
		!reflect.DeepEqual(s.Unset, []string{"OLDVAR"}) || !reflect.DeepEqual(s.SecretVars, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("%+v", s)
	}
	if _, err := Parse([]byte("v2\ncwd /x\n")); err == nil {
		t.Fatal("unknown version accepted")
	}
	if _, err := Parse([]byte("v1\ncwd $'/x\n")); err == nil {
		t.Fatal("broken cwd accepted")
	}
	if s, err := Parse(nil); err != nil || s.Cwd != "" {
		t.Fatal("empty file")
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"FOO", "_x", "a1"} {
		if !ValidName(n, false) {
			t.Errorf("%q", n)
		}
	}
	for _, n := range []string{"", "1a", "a-b", "a b", "a;b", strings.Repeat("a", 257)} {
		if ValidName(n, false) {
			t.Errorf("%q valid", n)
		}
	}
	if !ValidName("g.s-1", true) || ValidName("a b", true) || ValidName("a'b", true) {
		t.Error("alias names")
	}
}

func FuzzUnquote(f *testing.F) {
	for _, s := range tricky {
		f.Add(AnsiQuote(s))
		f.Add(s)
	}
	f.Add(`$'\U0010FFFF\uD800\777'`)
	f.Fuzz(func(t *testing.T, w string) {
		_, _ = Unquote(w)
	})
}

func FuzzAnsiQuoteRoundTrip(f *testing.F) {
	for _, s := range tricky {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := Unquote(AnsiQuote(s))
		if err != nil || got != s {
			t.Fatalf("%q → %q → %q (%v)", s, AnsiQuote(s), got, err)
		}
		_ = utf8.ValidString(s)
	})
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("v1\nshell zsh\ncwd $'/a b'\nenv X $'1'\nalias a $'b'\nfunc f $'g'\ndir /x\nsecret K\nunset U\nclosed\n"))
	f.Add([]byte("v1\ncwd\nenv\nenv X\n"))
	f.Add([]byte("v1\npid 99999999999999999999\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := Parse(b)
		if err != nil {
			return
		}
		for k := range s.Env {
			if !ValidName(k, false) {
				t.Fatalf("invalid env name %q", k)
			}
		}
		for _, k := range s.Unset {
			if !ValidName(k, false) {
				t.Fatalf("invalid unset %q", k)
			}
		}
	})
}
