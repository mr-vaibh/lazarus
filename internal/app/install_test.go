package app

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A settings.json shaped like a real one: other tools' hooks on the same events, odd key order.
const realisticSettings = `{
  "model": "opus[1m]",
  "hooks": {
    "SessionStart": [
      {
        "matcher": "startup|resume",
        "hooks": [
          {
            "type": "command",
            "command": "'/opt/homebrew/bin/other' hook session-start",
            "timeout": 5
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "\"/usr/bin/python3\" \"/Users/x/capture.py\"",
            "timeout": 10
          }
        ]
      }
    ]
  },
  "enabledPlugins": {
    "swift-lsp@claude-plugins-official": true
  },
  "theme": "dark",
  "autoMode": {
    "environment": [
      "### Org-wide — text with unicode escapes"
    ]
  }
}
`

func TestInstallUninstallByteIdentical(t *testing.T) {
	a, _ := testApp(t, "boot-1")
	a.Out = io.Discard
	home := t.TempDir()
	files := map[string]string{
		".claude/settings.json": realisticSettings,
		".tmux.conf":            "set -g mouse on\n# no trailing newline next",
		".zshrc":                "export PATH=\"$HOME/bin:$PATH\"\n",
	}
	for p, c := range files {
		must := filepath.Join(home, p)
		if err := os.MkdirAll(filepath.Dir(must), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(must, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	o := a.defaultInstallOpts(home)
	o.NoService, o.NoDoctor = true, true
	if err := a.Install(o); err != nil {
		t.Fatal(err)
	}
	// installed: our hooks merged next to the others, the others untouched
	b, _ := os.ReadFile(filepath.Join(home, ".claude/settings.json"))
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("settings not valid JSON: %v", err)
	}
	if !bytes.Contains(b, []byte("other' hook session-start")) || !bytes.Contains(b, []byte(" hook claude SessionStart")) {
		t.Fatalf("hooks not merged:\n%s", b)
	}
	if i, j := bytes.Index(b, []byte(`"model"`)), bytes.Index(b, []byte(`"theme"`)); i < 0 || j < i {
		t.Fatalf("key order changed:\n%s", b)
	}
	// idempotent
	snap := map[string][]byte{}
	for p := range files {
		snap[p], _ = os.ReadFile(filepath.Join(home, p))
	}
	if err := a.Install(o); err != nil {
		t.Fatal(err)
	}
	for p := range files {
		if now, _ := os.ReadFile(filepath.Join(home, p)); !bytes.Equal(now, snap[p]) {
			t.Fatalf("second install changed %s", p)
		}
	}
	if err := a.Uninstall(false, true); err != nil {
		t.Fatal(err)
	}
	for p, c := range files {
		got, _ := os.ReadFile(filepath.Join(home, p))
		if string(got) != c {
			t.Errorf("test 17: %s not byte-identical after uninstall:\n got %q\nwant %q", p, got, c)
		}
	}
}

func TestUninstallKeepsUserEditsMadeAfterInstall(t *testing.T) {
	a, _ := testApp(t, "boot-1")
	a.Out = io.Discard
	home := t.TempDir()
	rc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(rc, []byte("alias a=b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := InstallOpts{Rcs: []string{rc}, NoService: true, NoDoctor: true}
	if err := a.Install(o); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(rc, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("alias later=yes\n")
	_ = f.Close()
	if err := a.Uninstall(false, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(rc)
	if string(got) != "alias a=b\nalias later=yes\n" || strings.Contains(string(got), "lazarus") {
		t.Fatalf("got %q", got)
	}
}
