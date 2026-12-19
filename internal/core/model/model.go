// Package model holds the plain data types Lazarus saves and restores.
// It has no OS, terminal or shell dependencies.
package model

import "time"

// SchemaVersion is the current on-disk schema version for every file Lazarus writes.
const SchemaVersion = 1

// Snapshot is one full saved state of the terminal, multiplexers, panes and shells.
type Snapshot struct {
	SchemaVersion   int                    `json:"schema_version"`
	ID              string                 `json:"id"` // sortable timestamp id, e.g. 20261219T195501.123Z
	BootID          string                 `json:"boot_id"`
	CreatedAt       time.Time              `json:"created_at"`
	TerminalRunning bool                   `json:"terminal_running"`
	RestoredInBoot  *string                `json:"restored_in_boot"`
	Host            string                 `json:"host,omitempty"`
	Terminal        *TerminalState         `json:"terminal,omitempty"`
	Mux             []MuxState             `json:"mux,omitempty"`
	Panes           map[string]PaneRecord  `json:"panes,omitempty"`    // by pane UUID
	Shells          map[string]ShellState  `json:"shells,omitempty"`   // by pane UUID
	Programs        map[string]PaneProgram `json:"programs,omitempty"` // by pane UUID: what ran in the pane
	Warnings        []string               `json:"warnings,omitempty"`
}

// Rect is a window frame in points.
type Rect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// TerminalState is the terminal application's window/tab/split structure.
type TerminalState struct {
	App           string   `json:"app"` // iterm2 | kitty | wezterm
	Windows       []Window `json:"windows"`
	FocusedWindow string   `json:"focused_window,omitempty"`
}

// Window is one terminal window.
type Window struct {
	ID            string `json:"id"`
	Number        int    `json:"number,omitempty"`
	Frame         Rect   `json:"frame"`
	Display       string `json:"display,omitempty"`
	Fullscreen    bool   `json:"fullscreen,omitempty"`
	Minimized     bool   `json:"minimized,omitempty"`
	TitleOverride string `json:"title_override,omitempty"` // hand-set title; empty means automatic
	Tabs          []Tab  `json:"tabs"`
	SelectedTab   int    `json:"selected_tab"`
}

// Tab is one tab with its split tree.
type Tab struct {
	ID            string     `json:"id"`
	TitleOverride string     `json:"title_override,omitempty"`
	Root          *SplitNode `json:"root"`
	ActiveSession string     `json:"active_session,omitempty"`
	TmuxCC        bool       `json:"tmux_cc,omitempty"` // tab belongs to an iTerm2 tmux integration (-CC) window
	Layout        string     `json:"layout,omitempty"`  // kitty/wezterm layout name
}

// SplitNode is a node of a tab's split tree: either a leaf with a Session or a container with Children.
// Vertical means children are laid out side by side (a vertical divider).
type SplitNode struct {
	Vertical bool         `json:"vertical,omitempty"`
	Children []*SplitNode `json:"children,omitempty"`
	Session  *TermSession `json:"session,omitempty"`
}

// TermSession is one terminal session (a leaf pane in the terminal app).
type TermSession struct {
	ID           string  `json:"id"`
	PaneUUID     string  `json:"pane_uuid,omitempty"`
	NameOverride string  `json:"name_override,omitempty"` // hand-set session name
	AutoName     string  `json:"auto_name,omitempty"`
	Profile      string  `json:"profile,omitempty"`
	Badge        string  `json:"badge,omitempty"`
	TabColor     string  `json:"tab_color,omitempty"`
	FontSize     float64 `json:"font_size,omitempty"`
	Cols         int     `json:"cols,omitempty"`
	Rows         int     `json:"rows,omitempty"`
	TTY          string  `json:"tty,omitempty"`
	Cwd          string  `json:"cwd,omitempty"`
	TmuxSocket   string  `json:"tmux_socket,omitempty"`  // attached tmux client: socket
	TmuxSession  string  `json:"tmux_session,omitempty"` // attached tmux client: session name
	TmuxCC       bool    `json:"tmux_cc,omitempty"`
	Scroll       *Scroll `json:"scroll,omitempty"`
}

// Leaves returns the sessions of a split tree in order.
func (n *SplitNode) Leaves() []*TermSession {
	if n == nil {
		return nil
	}
	if n.Session != nil {
		return []*TermSession{n.Session}
	}
	var out []*TermSession
	for _, c := range n.Children {
		out = append(out, c.Leaves()...)
	}
	return out
}

// Scroll references saved scrollback: content-defined chunks in the scroll store, oldest first.
type Scroll struct {
	Chunks []string `json:"chunks"`
	Lines  int      `json:"lines"`
	Sig    string   `json:"sig,omitempty"` // cheap change signature (e.g. history_size:cursor_y)
}

// MuxState is one tmux server.
type MuxState struct {
	Socket        string            `json:"socket"` // absolute socket path
	Sessions      []MuxSession      `json:"sessions"`
	Buffers       []MuxBuffer       `json:"buffers,omitempty"`
	ServerOptions map[string]string `json:"server_options,omitempty"` // differences from reference
	Clients       []MuxClient       `json:"clients,omitempty"`
	LastSession   string            `json:"last_session,omitempty"`
}

// MuxClient is an attached tmux client.
type MuxClient struct {
	TTY         string `json:"tty"`
	Session     string `json:"session"`
	ControlMode bool   `json:"control_mode,omitempty"`
	LastSession string `json:"last_session,omitempty"`
	Activity    int64  `json:"activity,omitempty"`
}

// MuxBuffer is a tmux paste buffer.
type MuxBuffer struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

// MuxSession is a tmux session.
type MuxSession struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Created      int64             `json:"created"`
	LastAttached int64             `json:"last_attached,omitempty"`
	Attached     bool              `json:"attached,omitempty"`
	Group        string            `json:"group,omitempty"`
	Windows      []MuxWindow       `json:"windows"`
	Env          map[string]string `json:"env,omitempty"`
	Options      map[string]string `json:"options,omitempty"`
}

// MuxWindow is a tmux window as linked into a session at Index.
type MuxWindow struct {
	ID              string            `json:"id"`
	Index           int               `json:"index"`
	Name            string            `json:"name"`
	AutomaticRename bool              `json:"automatic_rename"`
	Layout          string            `json:"layout"`
	Zoomed          bool              `json:"zoomed,omitempty"`
	Active          bool              `json:"active,omitempty"`
	Last            bool              `json:"last,omitempty"`
	Linked          bool              `json:"linked,omitempty"`
	Panes           []MuxPane         `json:"panes"`
	Options         map[string]string `json:"options,omitempty"`
}

// MuxPane is one tmux pane.
type MuxPane struct {
	ID          string            `json:"id"`
	Index       int               `json:"index"`
	Title       string            `json:"title,omitempty"`
	Cwd         string            `json:"cwd,omitempty"`
	PID         int               `json:"pid,omitempty"`
	TTY         string            `json:"tty,omitempty"`
	Active      bool              `json:"active,omitempty"`
	PaneUUID    string            `json:"pane_uuid,omitempty"`
	ScrollPos   int               `json:"scroll_pos,omitempty"`
	InMode      bool              `json:"in_mode,omitempty"`
	HistorySize int               `json:"history_size,omitempty"`
	CursorY     int               `json:"cursor_y,omitempty"`
	Width       int               `json:"width,omitempty"`
	Height      int               `json:"height,omitempty"`
	Scroll      *Scroll           `json:"scroll,omitempty"`
	Options     map[string]string `json:"options,omitempty"`
	Dead        bool              `json:"dead,omitempty"`
}

// PaneRecord is the per-pane file written by the Claude hook (state/panes/<uuid>.json).
type PaneRecord struct {
	SchemaVersion int            `json:"schema_version"`
	PaneUUID      string         `json:"pane_uuid"`
	Location      PaneLocation   `json:"location"`
	Claude        *ClaudeSession `json:"claude,omitempty"`
	Activity      *Activity      `json:"activity,omitempty"`
	UpdatedAt     time.Time      `json:"updated_at"`
	ClosedAt      *time.Time     `json:"closed_at,omitempty"`
}

// PaneLocation says where a pane currently lives. These ids change on restore; the UUID does not.
type PaneLocation struct {
	TmuxSocket   string `json:"tmux_socket,omitempty"`
	TmuxPane     string `json:"tmux_pane,omitempty"`
	ITermSession string `json:"iterm_session,omitempty"`
	KittyWindow  string `json:"kitty_window,omitempty"`
	WeztermPane  string `json:"wezterm_pane,omitempty"`
	TTY          string `json:"tty,omitempty"`
}

// ClaudeSession describes the Claude Code session running in a pane.
type ClaudeSession struct {
	SessionID      string    `json:"session_id"`
	TranscriptPath string    `json:"transcript_path,omitempty"`
	Cwd            string    `json:"cwd"`
	PID            int       `json:"pid,omitempty"`
	Args           []string  `json:"args"` // normalised: ["claude", flags...] without resume/continue
	Model          string    `json:"model,omitempty"`
	PermissionMode string    `json:"permission_mode,omitempty"`
	Headless       bool      `json:"headless,omitempty"`
	ModelSwitched  bool      `json:"model_switched,omitempty"` // /model was used; pass --model on resume
	StartedAt      time.Time `json:"started_at"`
	Source         string    `json:"source,omitempty"` // SessionStart source
	Children       []Process `json:"children,omitempty"`
}

// Activity states.
const (
	StateWorking      = "working"
	StateWaitingForMe = "waiting_for_me"
	StateIdle         = "idle"
	StateEnded        = "ended"
)

// Activity is what a Claude session was doing, from hook events.
type Activity struct {
	State             string              `json:"state"`
	TurnStartedAt     *time.Time          `json:"turn_started_at,omitempty"`
	PromptExcerpt     string              `json:"prompt_excerpt,omitempty"`
	InFlightTools     map[string]ToolCall `json:"in_flight_tools,omitempty"`
	InFlightSubagents map[string]ToolCall `json:"in_flight_subagents,omitempty"`
	LastCompletedTool *ToolCall           `json:"last_completed_tool,omitempty"`
	Message           string              `json:"message,omitempty"`
	UpdatedAt         time.Time           `json:"updated_at"`
}

// ToolCall is one tool invocation seen by the hooks.
type ToolCall struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Summary   string    `json:"summary,omitempty"`
	FilePath  string    `json:"file_path,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// Process is a saved process: argv, cwd and a chosen part of its environment.
type Process struct {
	PID       int               `json:"pid"`
	PPID      int               `json:"ppid,omitempty"`
	PGID      int               `json:"pgid,omitempty"`
	Argv      []string          `json:"argv"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	StartedAt time.Time         `json:"started_at,omitempty"`
	Stdout    string            `json:"stdout,omitempty"` // redirect target if it was a regular file
}

// Program kinds.
const (
	KindShell    = "shell"
	KindClaude   = "claude"
	KindHeadless = "headless"
	KindEditor   = "editor"
	KindProgram  = "program"
)

// Program classes (§11.C).
const (
	ClassAutoRestart = "auto_restart"
	ClassNeverAuto   = "never_auto"
	ClassReady       = "ready"
)

// PaneProgram is the merged answer to "what was running in this pane" (§7.4).
type PaneProgram struct {
	Kind  string    `json:"kind"`
	Class string    `json:"class,omitempty"`
	Job   []Process `json:"job,omitempty"` // the foreground job and its children
}

// ShellState is the saved state of an interactive shell (state/shell/<uuid>.env).
type ShellState struct {
	PaneUUID   string            `json:"pane_uuid"`
	Shell      string            `json:"shell"` // zsh | bash
	PID        int               `json:"pid,omitempty"`
	Cwd        string            `json:"cwd"`
	Env        map[string]string `json:"env,omitempty"`
	Unset      []string          `json:"unset,omitempty"`
	SecretVars []string          `json:"secret_vars,omitempty"` // names only; values live in the secret store
	Aliases    map[string]string `json:"aliases,omitempty"`
	Functions  map[string]string `json:"functions,omitempty"`
	DirStack   []string          `json:"dirstack,omitempty"`
	Venv       string            `json:"venv,omitempty"`
	Conda      string            `json:"conda,omitempty"`
	Nvm        string            `json:"nvm,omitempty"`
	Pyenv      string            `json:"pyenv,omitempty"`
	Asdf       string            `json:"asdf,omitempty"`
	TmuxPane   string            `json:"tmux_pane,omitempty"`
	Tmux       string            `json:"tmux,omitempty"`
	ITermID    string            `json:"iterm_session,omitempty"`
	KittyID    string            `json:"kitty_window,omitempty"`
	WeztermID  string            `json:"wezterm_pane,omitempty"`
	TTY        string            `json:"tty,omitempty"`
	Closed     bool              `json:"closed,omitempty"`
	UpdatedAt  time.Time         `json:"updated_at"`
}

// AgentEvent is a parsed Claude Code hook event.
type AgentEvent struct {
	Event          string
	SessionID      string
	TranscriptPath string
	Cwd            string
	Source         string
	Reason         string
	PermissionMode string
	Prompt         string
	ToolName       string
	ToolUseID      string
	ToolSummary    string
	FilePath       string
	ToolFailed     bool
	Message        string
	NotifType      string
	AgentID        string
	Model          string
	Internal       bool
	Time           time.Time
}

// ProcEntry is one row of the process table (cheap fields only; argv/cwd are fetched on demand).
type ProcEntry struct {
	PID       int       `json:"pid"`
	PPID      int       `json:"ppid"`
	PGID      int       `json:"pgid"`
	TPGID     int       `json:"tpgid"` // foreground process group of the controlling tty
	TTY       string    `json:"tty,omitempty"`
	Comm      string    `json:"comm"`
	StartedAt time.Time `json:"started_at"`
}
