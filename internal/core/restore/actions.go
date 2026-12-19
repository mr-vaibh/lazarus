// Package restore turns a snapshot plus the live state into a list of actions (Plan) and runs
// them (executor). Plan is a pure function so it can be tested with golden files and printed
// by --dry-run.
package restore

import (
	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// MuxAction is one tmux command (argv without "tmux -S <socket>").
type MuxAction struct {
	Argv []string `json:"argv"`
	Desc string   `json:"desc,omitempty"`
	// Optional failures are logged but don't count as warnings.
	Optional bool `json:"optional,omitempty"`
}

// Terminal action kinds.
const (
	TAWindow       = "window"        // create window Ref with first session Session running Command
	TATab          = "tab"           // create tab Ref in Window with first session Session
	TASplit        = "split"         // split session Of → new session Session
	TALayout       = "layout"        // set split sizes of Tab from Root
	TASessionProps = "session-props" // name/badge/colour/profile/font
	TATabTitle     = "tab-title"
	TAWindowTitle  = "window-title"
	TAWindowFrame  = "window-frame"
	TASelectTab    = "select-tab"
	TAFocus        = "focus" // focus session (and its window)
	TAKeep         = "keep"  // existing live session matched by pane UUID; left alone
)

// TerminalAction is one step of terminal restore. Refs are plan-local names (w1, t1, s1) that the
// adapter maps to real ids as it creates objects.
type TerminalAction struct {
	Kind       string           `json:"kind"`
	Ref        string           `json:"ref,omitempty"`
	Window     string           `json:"window,omitempty"`
	Tab        string           `json:"tab,omitempty"`
	Session    string           `json:"session,omitempty"`
	Of         string           `json:"of,omitempty"`
	Vertical   bool             `json:"vertical,omitempty"`
	Before     bool             `json:"before,omitempty"`
	Command    []string         `json:"command,omitempty"`
	Frame      *model.Rect      `json:"frame,omitempty"`
	Fullscreen bool             `json:"fullscreen,omitempty"`
	Minimized  bool             `json:"minimized,omitempty"`
	Title      string           `json:"title,omitempty"`
	Props      *SessionProps    `json:"props,omitempty"`
	Root       *model.SplitNode `json:"root,omitempty"`    // for TALayout: sizes per leaf, leaves carry Ref in ID
	LiveID     string           `json:"live_id,omitempty"` // for TAKeep
	Desc       string           `json:"desc,omitempty"`
}

// SessionProps are cosmetic session properties.
type SessionProps struct {
	Name     string  `json:"name,omitempty"`
	Badge    string  `json:"badge,omitempty"`
	TabColor string  `json:"tab_color,omitempty"`
	Profile  string  `json:"profile,omitempty"`
	FontSize float64 `json:"font_size,omitempty"`
}

// Launch is what one restored pane runs: its restore script (sourced by the shell on start).
type Launch struct {
	PaneUUID string        `json:"pane_uuid"`
	Where    string        `json:"where"` // human-readable location
	Shell    string        `json:"shell"`
	Kind     string        `json:"kind"`             // model.Kind*
	Class    string        `json:"class,omitempty"`  // for programs
	Script   []string      `json:"script"`           // sourced at shell start (after rc files)
	Prompt   []string      `json:"prompt,omitempty"` // sourced at the first prompt: programs
	Scroll   *model.Scroll `json:"scroll,omitempty"`
	// Claude/agent launch details, consumed by `lazarus launch-cmd`.
	Agent *AgentLaunch `json:"agent,omitempty"`
	// Program is the command line to restart / offer.
	Program string `json:"program,omitempty"`
}

// AgentLaunch describes how a Claude session is brought back.
type AgentLaunch struct {
	SessionID   string               `json:"session_id"`
	Cwd         string               `json:"cwd"`
	Args        []string             `json:"args"` // normalised args, without resume
	Headless    bool                 `json:"headless,omitempty"`
	Continue    bool                 `json:"continue"` // auto-continue with briefing
	Waiting     bool                 `json:"waiting,omitempty"`
	Briefing    string               `json:"briefing,omitempty"`
	Batch       int                  `json:"batch"`      // launch batch number (0-based)
	StartAt     float64              `json:"start_at_s"` // seconds after restore start
	Transcript  bool                 `json:"transcript"` // transcript exists
	UnsentInput string               `json:"unsent_input,omitempty"`
	Stdout      string               `json:"stdout,omitempty"`
	Session     *model.ClaudeSession `json:"session,omitempty"`
}

// Plan is the full restore plan.
type Plan struct {
	SnapshotID string           `json:"snapshot_id"`
	Mux        []MuxPlan        `json:"mux,omitempty"`
	Terminal   []TerminalAction `json:"terminal,omitempty"`
	Launches   []Launch         `json:"launches,omitempty"`
	Commands   []string         `json:"commands,omitempty"` // manual fallback commands (§10.6)
	Warnings   []string         `json:"warnings,omitempty"`
	Summary    Summary          `json:"summary"`
	GraceS     int              `json:"grace_s"`
	AskStale   bool             `json:"ask_stale,omitempty"`
}

// MuxPlan is the commands for one tmux server.
type MuxPlan struct {
	Socket  string      `json:"socket"`
	Live    bool        `json:"live"` // server was already running
	Actions []MuxAction `json:"actions"`
}

// Summary counts what the restore does.
type Summary struct {
	Windows    int      `json:"windows"`
	Tabs       int      `json:"tabs"`
	Panes      int      `json:"panes"`
	TmuxSess   int      `json:"tmux_sessions"`
	Claude     int      `json:"claude"`
	Continued  []string `json:"continued,omitempty"`
	NeedsYou   []string `json:"needs_you,omitempty"`
	Restarted  []string `json:"restarted,omitempty"`
	Ready      []string `json:"ready,omitempty"`
	NeverAuto  []string `json:"never_auto,omitempty"`
	Reattached []string `json:"reattached,omitempty"`
}
