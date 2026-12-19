// Package claudecode adapts Claude Code: hook payload parsing, argv normalisation and the
// resume command. Facts verified against Claude Code 2.1.311 (see DECISIONS.md, docs/research/claude-code.md).
package claudecode

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/resume"
)

// Events Lazarus registers. Only events known to the installed Claude Code may be registered:
// an unknown event name makes interactive startup stop at a settings warning.
var Events = []string{"SessionStart", "SessionEnd", "UserPromptSubmit", "Stop", "Notification",
	"SubagentStop", "PreToolUse", "PostToolUse", "PostToolUseFailure", "PostModelSwitch"}

// FileTools are the tools that write files (journaled, §9.6).
var FileTools = map[string]bool{"Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true}

// SubagentTools are the names of the subagent tool ("Agent" in hooks, "Task" in older versions).
var SubagentTools = map[string]bool{"Agent": true, "Task": true}

// Adapter implements ports.Agent.
type Adapter struct{}

type payload struct {
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path"`
	Cwd            string          `json:"cwd"`
	HookEventName  string          `json:"hook_event_name"`
	PermissionMode string          `json:"permission_mode"`
	Source         string          `json:"source"`
	Reason         string          `json:"reason"`
	Model          string          `json:"model"`
	ToModel        string          `json:"to_model"`
	Prompt         string          `json:"prompt"`
	ToolName       string          `json:"tool_name"`
	ToolUseID      string          `json:"tool_use_id"`
	ToolInput      json.RawMessage `json:"tool_input"`
	Message        string          `json:"message"`
	NotifType      string          `json:"notification_type"`
	AgentID        string          `json:"agent_id"`
	AgentType      *string         `json:"agent_type"`
}

// ParseHook parses one hook payload. The event argument wins over hook_event_name.
func (Adapter) ParseHook(event string, stdin []byte, _ map[string]string) (model.AgentEvent, error) {
	var p payload
	if err := json.Unmarshal(stdin, &p); err != nil {
		return model.AgentEvent{}, fmt.Errorf("parse %s payload: %w", event, err)
	}
	if event == "" {
		event = p.HookEventName
	}
	ev := model.AgentEvent{Event: event, SessionID: p.SessionID, TranscriptPath: p.TranscriptPath, Cwd: p.Cwd,
		Source: p.Source, Reason: p.Reason, PermissionMode: p.PermissionMode, ToolName: p.ToolName,
		ToolUseID: p.ToolUseID, Message: resume.Excerpt(p.Message, 200), NotifType: p.NotifType, AgentID: p.AgentID,
		Time: time.Now()}
	if p.Model != "" {
		ev.Model = p.Model
	}
	if p.ToModel != "" {
		ev.Model = p.ToModel
	}
	if p.Prompt != "" {
		ev.Prompt = resume.Excerpt(p.Prompt, 500)
	}
	if p.AgentType != nil && *p.AgentType == "" && event == "SubagentStop" {
		ev.AgentID = "" // internal helper, not a real subagent
		ev.Internal = true
	}
	if len(p.ToolInput) > 0 && p.ToolInput[0] == '{' {
		var in map[string]any
		if json.Unmarshal(p.ToolInput, &in) == nil {
			ev.ToolSummary, ev.FilePath = resume.DescribeTool(p.ToolName, in)
		}
	}
	if event == "PostToolUseFailure" {
		ev.ToolFailed = true
	}
	return ev, nil
}

// Apply folds an event into a pane record (§9.3).
func Apply(rec *model.PaneRecord, ev model.AgentEvent) {
	now := ev.Time
	if now.IsZero() {
		now = time.Now()
	}
	rec.UpdatedAt = now
	c := rec.Claude
	newSession := c == nil || (ev.SessionID != "" && c.SessionID != ev.SessionID)
	if newSession && ev.SessionID != "" {
		old := c
		c = &model.ClaudeSession{SessionID: ev.SessionID, StartedAt: now}
		if old != nil {
			c.Args, c.PID, c.Model, c.PermissionMode, c.Headless = old.Args, old.PID, old.Model, old.PermissionMode, old.Headless
		}
		rec.Claude = c
		rec.Activity = &model.Activity{State: model.StateIdle, UpdatedAt: now}
	}
	if c == nil {
		return
	}
	if ev.TranscriptPath != "" {
		c.TranscriptPath = ev.TranscriptPath
	}
	if ev.Cwd != "" && (c.Cwd == "" || ev.Event == "SessionStart") {
		c.Cwd = ev.Cwd
	}
	if ev.PermissionMode != "" {
		c.PermissionMode = ev.PermissionMode
	}
	if ev.Model != "" {
		c.Model = ev.Model
		if ev.Event == "PostModelSwitch" {
			c.ModelSwitched = true
		}
	}
	a := rec.Activity
	if a == nil {
		a = &model.Activity{State: model.StateIdle}
		rec.Activity = a
	}
	a.UpdatedAt = now
	switch ev.Event {
	case "SessionStart":
		c.Source = ev.Source
		// SessionStart also fires when a (possibly new) claude process resumes the same session id.
		// StartedAt guards against pid reuse (process start must not be later than this), so it
		// must move forward with every start; otherwise a resumed claude looks dead and gets
		// resumed again after a partial crash.
		c.StartedAt = now
		rec.ClosedAt = nil
		if newSession {
			a.State = model.StateIdle
		}
	case "UserPromptSubmit":
		a.State = model.StateWorking
		t := now
		a.TurnStartedAt = &t
		a.PromptExcerpt = ev.Prompt
		a.InFlightTools, a.InFlightSubagents = nil, nil
		a.Message = ""
	case "PreToolUse":
		a.State = model.StateWorking
		a.Message = ""
		call := model.ToolCall{ID: ev.ToolUseID, Name: ev.ToolName, Summary: ev.ToolSummary, FilePath: ev.FilePath, StartedAt: now}
		if call.ID == "" {
			call.ID = ev.ToolName + "@" + now.Format(time.RFC3339Nano)
		}
		if SubagentTools[ev.ToolName] {
			if a.InFlightSubagents == nil {
				a.InFlightSubagents = map[string]model.ToolCall{}
			}
			a.InFlightSubagents[call.ID] = call
		} else {
			if a.InFlightTools == nil {
				a.InFlightTools = map[string]model.ToolCall{}
			}
			a.InFlightTools[call.ID] = call
		}
	case "PostToolUse", "PostToolUseFailure":
		if a.State == model.StateWaitingForMe {
			a.State = model.StateWorking
		}
		var done model.ToolCall
		var ok bool
		if done, ok = a.InFlightTools[ev.ToolUseID]; ok {
			delete(a.InFlightTools, ev.ToolUseID)
		} else if done, ok = a.InFlightSubagents[ev.ToolUseID]; ok {
			delete(a.InFlightSubagents, ev.ToolUseID)
		}
		if !ok {
			done = model.ToolCall{ID: ev.ToolUseID, Name: ev.ToolName, Summary: ev.ToolSummary, FilePath: ev.FilePath}
		}
		a.LastCompletedTool = &done
	case "SubagentStop":
		// Subagents are tracked by their Agent tool call; PostToolUse(Agent) removes them.
	case "Notification":
		switch ev.NotifType {
		case "permission_prompt", "elicitation_dialog":
			a.State = model.StateWaitingForMe
			a.Message = ev.Message
		case "idle_prompt":
			if a.State != model.StateWorking {
				a.State = model.StateIdle
			}
		}
	case "Stop":
		a.State = model.StateIdle
		a.InFlightTools, a.InFlightSubagents = nil, nil
		a.Message = ""
	case "SessionEnd":
		if ev.Reason != "clear" {
			a.State = model.StateEnded
			a.InFlightTools, a.InFlightSubagents = nil, nil
		}
	}
}

// valueFlags take a value (required or optional; commander consumes the next non-flag word).
var valueFlags = map[string]bool{
	"--agent": true, "--agents": true, "--append-system-prompt": true, "--append-system-prompt-file": true,
	"--autocompact": true, "--cloud": true, "-d": true, "--debug": true, "--debug-file": true,
	"--effort": true, "--environment": true, "--fallback-model": true, "--from-pr": true, "--input-format": true,
	"--json-schema": true, "--max-budget-usd": true, "--model": true, "-n": true, "--name": true,
	"--output-format": true, "--permission-mode": true, "--permission-prompts": true, "--plugin-url": true,
	"--prompt-suggestions": true, "--remote-control": true, "--remote-control-session-name-prefix": true,
	"-r": true, "--resume": true, "--session-id": true, "--setting-sources": true, "--settings": true,
	"--system-prompt": true, "--system-prompt-file": true, "--system-prompt-snapshot": true, "--teleport": true,
	"-w": true, "--worktree": true, "--permission-prompt-tool": true, "--max-turns": true,
}

// variadicFlags consume every following non-flag word.
var variadicFlags = map[string]bool{
	"--add-dir": true, "--allowedTools": true, "--allowed-tools": true, "--betas": true,
	"--disallowedTools": true, "--disallowed-tools": true, "--file": true, "--mcp-config": true,
	"--plugin-dir": true, "--tools": true,
}

// dropFlags are removed on restore: they pick/create a session or a worktree.
var dropFlags = map[string]bool{
	"-r": true, "--resume": true, "-c": true, "--continue": true, "--session-id": true, "--fork-session": true,
	"--from-pr": true, "--teleport": true, "-w": true, "--worktree": true, "--tmux": true, "--bg": true,
	"--background": true, "--cloud": true, "--desktop": true, "--permission-mode": true,
}

// NormalizeArgv turns a running claude's argv into ["claude", flags...]: drops the interpreter
// and script path, session-selection flags and positional prompts (§9.2).
func NormalizeArgv(argv []string) []string {
	if len(argv) == 0 {
		return []string{"claude"}
	}
	i := 1
	if b := path.Base(argv[0]); b != "claude" && len(argv) > 1 && (strings.Contains(argv[1], "claude-code") || path.Base(argv[1]) == "claude") {
		i = 2 // interpreter + script (node cli.js, or a shell wrapper named claude)
	}
	out := []string{"claude"}
	for i < len(argv) {
		a := argv[i]
		i++
		if a == "--" {
			break // rest is the prompt
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue // positional prompt
		}
		name, inline := a, false
		if k := strings.IndexByte(a, '='); k > 0 && strings.HasPrefix(a, "--") {
			name, inline = a[:k], true
		}
		drop := dropFlags[name]
		var vals []string
		if !inline {
			switch {
			case variadicFlags[name]:
				for i < len(argv) && !strings.HasPrefix(argv[i], "-") {
					vals = append(vals, argv[i])
					i++
				}
			case valueFlags[name]:
				if i < len(argv) && !strings.HasPrefix(argv[i], "-") {
					vals = append(vals, argv[i])
					i++
				}
			}
		}
		if drop {
			continue
		}
		out = append(out, a)
		out = append(out, vals...)
	}
	return out
}

// IsHeadless reports whether normalised args run in print mode.
func IsHeadless(args []string) bool {
	for _, a := range args {
		if a == "-p" || a == "--print" {
			return true
		}
	}
	return false
}

// ResumeCommand builds `claude --resume <id> <flags> [--permission-mode m] [-- briefing]`.
func (Adapter) ResumeCommand(s model.ClaudeSession, briefing string) []string {
	argv := []string{"claude", "--resume", s.SessionID}
	// Normalise again so a record with stale or hand-edited args can never carry
	// --continue/-c/--resume/--session-id/--fork-session into the resume command.
	if args := NormalizeArgv(append([]string{"claude"}, tailArgs(s.Args)...)); len(args) > 1 {
		argv = append(argv, args[1:]...)
	}
	argv = WithMode(argv, s)
	if briefing != "" {
		argv = append(argv, "--", briefing)
	}
	return argv
}

func tailArgs(a []string) []string {
	if len(a) == 0 {
		return nil
	}
	return a[1:]
}

// PermissionModeOf returns the value of --permission-mode in a raw claude argv, or "".
func PermissionModeOf(argv []string) string {
	for i, a := range argv {
		if a == "--" {
			return ""
		}
		if strings.HasPrefix(a, "--permission-mode=") {
			return strings.TrimPrefix(a, "--permission-mode=")
		}
		if a == "--permission-mode" && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

// WithMode appends --permission-mode (not restored by resume) and --model when /model changed it.
func WithMode(argv []string, s model.ClaudeSession) []string {
	has := func(f string) bool {
		for _, a := range argv {
			if a == f || strings.HasPrefix(a, f+"=") {
				return true
			}
		}
		return false
	}
	if m := s.PermissionMode; m != "" && !has("--permission-mode") {
		// Resume doesn't restore the mode (verified). Hooks report the manual mode as "default";
		// the flag calls it "manual". Without this a manual session would come back in the
		// user's default mode (e.g. auto) and act without asking.
		if m == "default" {
			m = "manual"
		}
		if !(m == "bypassPermissions" && has("--dangerously-skip-permissions")) {
			argv = append(argv, "--permission-mode", m)
		}
	}
	if s.ModelSwitched && s.Model != "" && !has("--model") {
		argv = append(argv, "--model", s.Model)
	}
	return argv
}
