package tmux

import (
	"strings"
	"testing"
)

func rec(fields ...string) string { return strings.Join(fields, sep) }

func TestParseLists(t *testing.T) {
	out := strings.Join([]string{
		rec("S", "$0", "work", "1700000000", "1700000500", "1", "1", "work"),
		rec("S", "$1", "work-2", "1700000100", "1700000900", "0", "1", "work"),
		rec("S", "$2", "odd name: x", "1700000200", "", "0", "0", ""),
		rec("W", "work", "@1", "1", "editor", "b25f,200x50,0,0{100x50,0,0,1,99x50,101,0,2}", "1", "1", "0", "1", "0", "200", "50"),
		rec("W", "work", "@2", "4", "zsh", "c0de,80x24,0,0,3", "0", "0", "1", "0", "on", "80", "24"),
		rec("W", "work-2", "@1", "1", "editor", "b25f,200x50,0,0{100x50,0,0,1,99x50,101,0,2}", "1", "1", "0", "1", "0", "200", "50"),
		rec("W", "nosuch", "@9", "0", "x", "", "0", "0", "0", "0", "1", "1", "1"),
		rec("W", "work", "short"),
		rec("P", "work", "1", "%1", "0", "my title", "/Users/me/my repo", "4242", "/dev/ttys003", "1", "0", "0", "1500", "23", "100", "50", "0"),
		rec("P", "work", "1", "%2", "1", "host.local", "/tmp", "4243", "/dev/ttys004", "0", "12", "1", "300", "5", "99", "50", "1"),
		rec("P", "work", "4", "%3", "0", "", "/", "1", "/dev/ttys005", "1", "", "", "", "", "", "", ""),
		rec("P", "work", "7", "%4", "0", "no window 7", "/", "1", "", "1", "", "", "", "", "", "", ""),
		rec("P", "nosuch", "1", "%5", "0", "", "/", "1", "", "1", "", "", "", "", "", "", ""),
		rec("P", "work", "1"),
		rec("C", "/dev/ttys010", "work", "1", "work-2", "1700001000"),
		rec("C", "/dev/ttys011"),
		rec("B", "buffer0", "12", "1700000300"),
		rec("B", "buffer1"),
		"garbage line",
		"",
	}, "\n")
	st, bufs := ParseLists("/tmp/tmux-501/default", out)
	if st.Socket != "/tmp/tmux-501/default" || len(st.Sessions) != 3 {
		t.Fatalf("%+v", st)
	}
	w := st.Sessions[0]
	if w.ID != "$0" || w.Name != "work" || w.Created != 1700000000 || w.LastAttached != 1700000500 || !w.Attached || w.Group != "work" {
		t.Fatalf("session %+v", w)
	}
	if st.Sessions[2].Group != "" || st.Sessions[2].Name != "odd name: x" || st.Sessions[2].Attached {
		t.Fatalf("ungrouped %+v", st.Sessions[2])
	}
	if len(w.Windows) != 2 {
		t.Fatalf("windows %+v", w.Windows)
	}
	ed := w.Windows[0]
	if ed.ID != "@1" || ed.Index != 1 || ed.Name != "editor" || !ed.Zoomed || !ed.Active || ed.Last || !ed.Linked || ed.AutomaticRename ||
		!strings.HasPrefix(ed.Layout, "b25f,200x50") {
		t.Fatalf("window %+v", ed)
	}
	if z := w.Windows[1]; z.Index != 4 || !z.AutomaticRename || !z.Last || z.Zoomed {
		t.Fatalf("window2 %+v", z)
	}
	if len(ed.Panes) != 2 || len(w.Windows[1].Panes) != 1 || len(st.Sessions[1].Windows[0].Panes) != 0 {
		t.Fatalf("panes %+v", ed.Panes)
	}
	p := ed.Panes[0]
	if p.ID != "%1" || p.Title != "my title" || p.Cwd != "/Users/me/my repo" || p.PID != 4242 || p.TTY != "/dev/ttys003" || !p.Active ||
		p.HistorySize != 1500 || p.CursorY != 23 || p.Width != 100 || p.Height != 50 || p.Dead || p.InMode {
		t.Fatalf("pane %+v", p)
	}
	if p2 := ed.Panes[1]; p2.ScrollPos != 12 || !p2.InMode || !p2.Dead {
		t.Fatalf("pane2 %+v", p2)
	}
	if len(st.Clients) != 1 || st.Clients[0].TTY != "/dev/ttys010" || !st.Clients[0].ControlMode || st.Clients[0].LastSession != "work-2" || st.Clients[0].Activity != 1700001000 {
		t.Fatalf("clients %+v", st.Clients)
	}
	if len(bufs) != 1 || bufs[0].name != "buffer0" || bufs[0].key != "12:1700000300" {
		t.Fatalf("bufs %+v", bufs)
	}
	if st.LastSession != "work-2" {
		t.Fatalf("last session %q", st.LastSession)
	}
	empty, b := ParseLists("/s", "")
	if len(empty.Sessions) != 0 || b != nil || empty.LastSession != "" {
		t.Fatal("empty")
	}
}

func TestParseOptionLine(t *testing.T) {
	cases := []struct{ in, k, v string }{
		{"synchronize-panes on", "synchronize-panes", "on"},
		{`status-left "#[fg=green]#S "`, "status-left", "#[fg=green]#S "},
		{`word-separators " -_@"`, "word-separators", " -_@"},
		{`@plugin 'tmux-plugins/tpm'`, "@plugin", "tmux-plugins/tpm"},
		{`status-right "say \"hi\" \\o/"`, "status-right", `say "hi" \o/`},
		{"FOO=bar=baz", "FOO", "bar=baz"},
		{"EMPTY=", "EMPTY", ""},
		{"lonely", "lonely", ""},
		{`default-command "x=1 sh"`, "default-command", "x=1 sh"},
		// recorded from tmux 3.6a show-options (values are vis-encoded by args_escape)
		{`@a a\\b`, "@a", `a\b`},
		{`@b "x y \"q\""`, "@b", `x y "q"`},
		{`@c esc\033[1~`, "@c", "esc\x1b[1~"},
		{`@d "cost $5 #x"`, "@d", "cost $5 #x"},
		{`@e nl\nx\ty`, "@e", "nl\nx\ty"},
		{`@f \#`, "@f", "#"},
		{`@g "it's"`, "@g", "it's"},
		{"@h é日", "@h", "é日"},
		{`@i \~home`, "@i", "~home"},
		{`@j ''`, "@j", ""},
		{`@k 'a\\"b'`, "@k", `a\"b`},
	}
	for _, tc := range cases {
		k, v := ParseOptionLine(tc.in)
		if k != tc.k || v != tc.v {
			t.Errorf("%q: got %q=%q want %q=%q", tc.in, k, v, tc.k, tc.v)
		}
	}
}

func TestUnquote(t *testing.T) {
	cases := map[string]string{`"a b"`: "a b", `'a "b"'`: `a "b"`, `"\\"`: `\`, `x`: "x", `"`: `"`, `''`: "", `"a\"`: `a\`,
		`'mismatch"`: `'mismatch"`, `\0x`: "\x00x", `a\r\a\b\v\f\sz`: "a\r\a\b\v\f z", `\101\1012`: "AA2", `trail\`: `trail\`}
	for in, want := range cases {
		if got := Unquote(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}

func FuzzParseLists(f *testing.F) {
	f.Add(strings.Join([]string{
		rec("S", "$0", "work", "1", "2", "1", "1", "work"),
		rec("W", "work", "@1", "1", "e", "b25f,200x50,0,0{100x50,0,0,1,99x50,101,0,2}", "1", "1", "0", "1", "0", "200", "50"),
		rec("P", "work", "1", "%1", "0", "t", "/", "1", "/dev/ttys1", "1", "0", "0", "1", "2", "3", "4", "0"),
		rec("C", "/dev/ttys1", "work", "0", "", "5"),
		rec("B", "buffer0", "1", "2"),
	}, "\n"))
	f.Add(rec("P", "x", "y") + "\n" + rec("W", "", "", "", "", "", "", "", "", "", "", "", ""))
	f.Add("S\x1f\x1f\x1f\x1f\x1f\x1f\x1f\nW\x1f\x1f\x1f-1\x1f\x1f\x1f\x1f\x1f\x1f\x1f\x1f\x1f\x1f\n")
	f.Fuzz(func(t *testing.T, out string) {
		st, _ := ParseLists("/s", out)
		for _, s := range st.Sessions {
			for _, w := range s.Windows {
				_ = len(w.Panes)
			}
		}
		for _, ln := range strings.Split(out, "\n") {
			k, _ := ParseOptionLine(ln)
			_ = k
			_ = Unquote(ln)
		}
	})
}
