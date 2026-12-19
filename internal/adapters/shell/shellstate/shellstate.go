// Package shellstate parses the state files the zsh/bash prompt hooks write
// (state/shell/<uuid>.env) and holds helpers shared by both shell adapters.
package shellstate

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Parse reads a state file. Lines are "key value" where value is a shell word
// ($'...' from zsh ${(qqqq)} or bash printf %q).
func Parse(b []byte) (model.ShellState, error) {
	var s model.ShellState
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	first := true
	for sc.Scan() {
		ln := sc.Text()
		if first {
			first = false
			if ln != "v1" {
				return s, fmt.Errorf("shell state: unknown version %q", ln)
			}
			continue
		}
		key, rest, _ := strings.Cut(ln, " ")
		switch key {
		case "shell":
			s.Shell = rest
		case "pid":
			s.PID, _ = strconv.Atoi(rest)
		case "closed":
			s.Closed = true
		case "cwd", "tty", "tmux", "tmux_pane", "iterm", "kitty", "wezterm", "venv", "conda", "nvm", "pyenv", "asdf", "dir":
			v, err := Unquote(rest)
			if err != nil {
				return s, fmt.Errorf("shell state %s: %w", key, err)
			}
			switch key {
			case "cwd":
				s.Cwd = v
			case "tty":
				s.TTY = v
			case "tmux":
				s.Tmux = v
			case "tmux_pane":
				s.TmuxPane = v
			case "iterm":
				s.ITermID = v
			case "kitty":
				s.KittyID = v
			case "wezterm":
				s.WeztermID = v
			case "venv":
				s.Venv = v
			case "conda":
				s.Conda = v
			case "nvm":
				s.Nvm = v
			case "pyenv":
				s.Pyenv = v
			case "asdf":
				s.Asdf = v
			case "dir":
				s.DirStack = append(s.DirStack, v)
			}
		case "env", "alias", "func":
			name, val, _ := strings.Cut(rest, " ")
			if !validName(name, key == "alias") {
				continue
			}
			v, err := Unquote(val)
			if err != nil {
				continue
			}
			switch key {
			case "env":
				if s.Env == nil {
					s.Env = map[string]string{}
				}
				s.Env[name] = v
			case "alias":
				if s.Aliases == nil {
					s.Aliases = map[string]string{}
				}
				s.Aliases[name] = v
			case "func":
				if s.Functions == nil {
					s.Functions = map[string]string{}
				}
				s.Functions[name] = v
			}
		case "unset":
			if validName(rest, false) {
				s.Unset = append(s.Unset, rest)
			}
		case "secret":
			if validName(rest, false) {
				s.SecretVars = append(s.SecretVars, rest)
			}
		}
	}
	return s, sc.Err()
}

func validName(n string, alias bool) bool {
	if n == "" || len(n) > 256 {
		return false
	}
	for i, r := range n {
		ok := r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || (i > 0 && r >= '0' && r <= '9')
		if alias && !ok {
			ok = strings.ContainsRune("-.:+@,%", r) || r >= '0' && r <= '9'
		}
		if !ok {
			return false
		}
	}
	return true
}

// ValidName reports whether n is a safe variable (or, with alias, alias/function) name.
func ValidName(n string, alias bool) bool { return validName(n, alias) }

// Unquote decodes one shell word: $'...' (ANSI-C), '...', "...", or backslash-escaped bare text.
func Unquote(w string) (string, error) {
	var b strings.Builder
	i := 0
	for i < len(w) {
		c := w[i]
		switch {
		case c == '$' && i+1 < len(w) && w[i+1] == '\'':
			i += 2
			for {
				if i >= len(w) {
					return "", fmt.Errorf("unterminated $'")
				}
				if w[i] == '\'' {
					i++
					break
				}
				if w[i] == '\\' && i+1 < len(w) {
					n, adv := ansiEscape(w[i+1:])
					b.WriteString(n)
					i += 1 + adv
					continue
				}
				b.WriteByte(w[i])
				i++
			}
		case c == '\'':
			j := strings.IndexByte(w[i+1:], '\'')
			if j < 0 {
				return "", fmt.Errorf("unterminated '")
			}
			b.WriteString(w[i+1 : i+1+j])
			i += j + 2
		case c == '"':
			i++
			for {
				if i >= len(w) {
					return "", fmt.Errorf("unterminated \"")
				}
				if w[i] == '"' {
					i++
					break
				}
				if w[i] == '\\' && i+1 < len(w) && strings.IndexByte("\"\\$`", w[i+1]) >= 0 {
					i++
				}
				b.WriteByte(w[i])
				i++
			}
		case c == '\\' && i+1 < len(w):
			b.WriteByte(w[i+1])
			i += 2
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), nil
}

// ansiEscape decodes the escape after a backslash in $'...'; returns text and bytes consumed.
func ansiEscape(s string) (string, int) {
	if s == "" {
		return "\\", 0
	}
	switch s[0] {
	case 'n':
		return "\n", 1
	case 't':
		return "\t", 1
	case 'r':
		return "\r", 1
	case 'a':
		return "\a", 1
	case 'b':
		return "\b", 1
	case 'e', 'E':
		return "\x1b", 1
	case 'f':
		return "\f", 1
	case 'v':
		return "\v", 1
	case '\\', '\'', '"', '?':
		return s[:1], 1
	case 'x':
		n := 1
		for n < 3 && n < len(s) && isHex(s[n]) {
			n++
		}
		v, err := strconv.ParseUint(s[1:n], 16, 8)
		if err != nil {
			return "x", 1
		}
		return string([]byte{byte(v)}), n
	case 'u', 'U':
		max := 5
		if s[0] == 'U' {
			max = 9
		}
		n := 1
		for n < max && n < len(s) && isHex(s[n]) {
			n++
		}
		v, err := strconv.ParseUint(s[1:n], 16, 32)
		if err != nil {
			return s[:1], 1
		}
		return string(rune(v)), n
	case 'c':
		if len(s) > 1 {
			return string([]byte{s[1] & 0x1f}), 2
		}
		return "c", 1
	}
	if s[0] >= '0' && s[0] <= '7' {
		n := 0
		for n < 3 && n < len(s) && s[n] >= '0' && s[n] <= '7' {
			n++
		}
		v, _ := strconv.ParseUint(s[:n], 8, 8)
		return string([]byte{byte(v)}), n
	}
	return "\\" + s[:1], 1
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// AnsiQuote encodes s as $'...' (valid in zsh and bash).
func AnsiQuote(s string) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size <= 1 {
			// invalid UTF-8: keep the raw byte so the value round-trips exactly
			fmt.Fprintf(&b, `\x%02x`, s[i])
			i++
			continue
		}
		i += size
		switch r {
		case '\'':
			b.WriteString(`\'`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\x%02x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteString("'")
	return b.String()
}
