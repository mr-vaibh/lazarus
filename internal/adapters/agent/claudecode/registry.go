package claudecode

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Dir is Claude Code's config directory: $CLAUDE_CONFIG_DIR, else ~/.claude.
func Dir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

// registryEntry is Claude Code's per-process file, <dir>/sessions/<pid>.json (verified on 2.1.x).
type registryEntry struct {
	PID       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	StartedAt int64  `json:"startedAt"` // unix ms
	Kind      string `json:"kind"`
	Status    string `json:"status"` // busy | idle | …
}

// FromRegistry finds the session of a running claude that Lazarus has no pane file for
// (started before install, or before its hooks were added) in Claude Code's own process
// registry. started is the process start time (guards against a stale file for a reused pid);
// argv is the process argv. It returns the session and its activity state ("" if unknown),
// or nil if the process isn't an interactive claude session.
func FromRegistry(dir string, pid int, started time.Time, argv []string) (*model.ClaudeSession, string) {
	b, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json")) // #nosec G304 -- claude's own dir
	if err != nil {
		return nil, ""
	}
	var r registryEntry
	if json.Unmarshal(b, &r) != nil || r.PID != pid || r.SessionID == "" || !validSessionID(r.SessionID) {
		return nil, ""
	}
	if r.Kind != "" && r.Kind != "interactive" {
		return nil, ""
	}
	if r.StartedAt > 0 && !started.IsZero() {
		if d := time.UnixMilli(r.StartedAt).Sub(started); d < -time.Minute || d > 10*time.Minute {
			return nil, "" // written by an earlier process with the same pid
		}
	}
	c := &model.ClaudeSession{SessionID: r.SessionID, Cwd: r.Cwd, Args: NormalizeArgv(argv),
		PermissionMode: PermissionModeOf(argv), StartedAt: started, Source: "registry"}
	c.Headless = IsHeadless(c.Args)
	c.TranscriptPath = transcriptPath(dir, r.Cwd, r.SessionID)
	if c.PermissionMode == "" && c.TranscriptPath != "" {
		c.PermissionMode = lastPermissionMode(c.TranscriptPath)
	}
	state := ""
	switch r.Status {
	case "busy":
		state = model.StateWorking
	case "idle":
		state = model.StateIdle
	}
	return c, state
}

func validSessionID(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == '-') {
			return false
		}
	}
	return true
}

// transcriptPath returns <dir>/projects/<cwd with every non-alphanumeric as '-'>/<id>.jsonl,
// else any project directory holding <id>.jsonl, else "".
func transcriptPath(dir, cwd, id string) string {
	proj := []byte(cwd)
	for i, c := range proj {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			proj[i] = '-'
		}
	}
	p := filepath.Join(dir, "projects", string(proj), id+".jsonl")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "projects", "*", id+".jsonl")); len(m) > 0 {
		return m[0]
	}
	return ""
}

// lastPermissionMode reads the newest "permissionMode" recorded in the transcript's tail.
func lastPermissionMode(path string) string {
	f, err := os.Open(path) // #nosec G304 -- claude's own transcript
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	for _, n := range []int64{256 << 10, 4 << 20} {
		off := st.Size() - n
		if off < 0 {
			off = 0
		}
		buf := make([]byte, st.Size()-off)
		if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
			return ""
		}
		key := []byte(`"permissionMode":"`)
		if i := bytes.LastIndex(buf, key); i >= 0 {
			rest := buf[i+len(key):]
			if j := bytes.IndexByte(rest, '"'); j > 0 && j < 40 {
				return string(rest[:j])
			}
		}
		if off == 0 {
			break
		}
	}
	return ""
}
