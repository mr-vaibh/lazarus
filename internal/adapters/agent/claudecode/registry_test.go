package claudecode

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

func TestFromRegistry(t *testing.T) {
	dir := t.TempDir()
	started := time.Date(2026, 12, 30, 7, 6, 11, 0, time.UTC)
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	id := "c02d9741-e8bb-4690-9728-93967a3586e4"
	ms := started.Add(time.Second).UnixMilli()
	write("sessions/6080.json", `{"pid":6080,"sessionId":"`+id+`","cwd":"/Users/me/Developer/beacon","startedAt":`+
		itoa(ms)+`,"kind":"interactive","status":"busy"}`)
	write("projects/-Users-me-Developer-beacon/"+id+".jsonl",
		`{"permissionMode":"default"}`+"\n"+strings.Repeat("x", 1000)+"\n"+`{"permissionMode":"auto","x":1}`+"\n")

	c, state := FromRegistry(dir, 6080, started, []string{"claude", "--resume", "old-id", "--model", "opus"})
	if c == nil {
		t.Fatal("not found")
	}
	if c.SessionID != id || c.Cwd != "/Users/me/Developer/beacon" || state != model.StateWorking ||
		c.PermissionMode != "auto" || !strings.HasSuffix(c.TranscriptPath, id+".jsonl") ||
		strings.Join(c.Args, " ") != "claude --model opus" {
		t.Fatalf("got %+v state %q", c, state)
	}
	// the flag on the command line wins over the transcript
	if c, _ := FromRegistry(dir, 6080, started, []string{"claude", "--permission-mode", "plan"}); c.PermissionMode != "plan" {
		t.Fatalf("mode %q", c.PermissionMode)
	}
	// a file left by an earlier process with the same pid is ignored
	if c, _ := FromRegistry(dir, 6080, started.Add(2*time.Hour), nil); c != nil {
		t.Fatalf("stale registry entry accepted: %+v", c)
	}
	// no file, other kinds, bad ids
	if c, _ := FromRegistry(dir, 1, started, nil); c != nil {
		t.Fatal("missing file")
	}
	write("sessions/7.json", `{"pid":7,"sessionId":"`+id+`","kind":"bg"}`)
	write("sessions/8.json", `{"pid":8,"sessionId":"../../etc"}`)
	write("sessions/9.json", `{"pid":10,"sessionId":"`+id+`"}`)
	for _, pid := range []int{7, 8, 9} {
		if c, _ := FromRegistry(dir, pid, started, nil); c != nil {
			t.Fatalf("pid %d accepted: %+v", pid, c)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
