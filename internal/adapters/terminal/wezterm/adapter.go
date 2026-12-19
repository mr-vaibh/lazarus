// Package wezterm implements ports.Terminal and ports.ScrollReader for WezTerm through
// `wezterm cli` (WezTerm documents no socket protocol for third-party clients, so this
// adapter starts subprocesses: one `wezterm cli list --format json` per snapshot).
package wezterm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// DefaultTimeout bounds one wezterm cli call.
const DefaultTimeout = 5 * time.Second

// Runner runs `wezterm <args>` with optional stdin and returns stdout.
type Runner func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)

// Options configures an Adapter.
type Options struct {
	Bin    string // default "wezterm"
	Run    Runner // default: exec Bin
	Logger *slog.Logger
	// SocketDir holds WezTerm's gui-sock-<pid> sockets; default SocketDir().
	SocketDir string
}

// Adapter implements ports.Terminal and ports.ScrollReader for WezTerm.
type Adapter struct {
	o   Options
	log *slog.Logger
}

var (
	_ ports.Terminal     = (*Adapter)(nil)
	_ ports.ScrollReader = (*Adapter)(nil)
)

// New returns an Adapter.
func New(o Options) *Adapter {
	if o.Bin == "" {
		o.Bin = "wezterm"
	}
	if o.SocketDir == "" {
		o.SocketDir = SocketDir()
	}
	l := o.Logger
	if l == nil {
		l = slog.Default()
	}
	a := &Adapter{o: o, log: l}
	if a.o.Run == nil {
		a.o.Run = a.execRun
	}
	return a
}

// SocketDir is where a WezTerm GUI puts its gui-sock-<pid> sockets:
// $XDG_RUNTIME_DIR/wezterm, else ~/.local/share/wezterm.
func SocketDir() string {
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
		return filepath.Join(x, "wezterm")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "wezterm")
}

// GUISockets lists gui-sock-* sockets in dir.
func GUISockets(dir string) []string {
	ms, _ := filepath.Glob(filepath.Join(dir, "gui-sock-*"))
	var out []string
	for _, m := range ms {
		if fi, err := os.Stat(m); err == nil && fi.Mode()&os.ModeSocket != 0 {
			out = append(out, m)
		}
	}
	return out
}

func (a *Adapter) execRun(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, a.o.Bin, args...) // #nosec G204 -- fixed binary, argv only
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("wezterm %s: %w (%s)", strings.Join(args[:min(len(args), 2)], " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// cli runs `wezterm cli --no-auto-start <args>`: never start a mux server as a side effect.
func (a *Adapter) cli(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return a.o.Run(ctx, stdin, append([]string{"cli", "--no-auto-start"}, args...)...)
}

// Name implements ports.Terminal.
func (a *Adapter) Name() string { return "wezterm" }

// Available reports whether a WezTerm GUI (or $WEZTERM_UNIX_SOCKET) answers `cli list`.
// No subprocess is started unless a socket exists.
func (a *Adapter) Available(ctx context.Context) bool {
	if os.Getenv("WEZTERM_UNIX_SOCKET") == "" && len(GUISockets(a.o.SocketDir)) == 0 {
		return false
	}
	_, err := a.list(ctx)
	return err == nil
}

// Pane is one entry of `wezterm cli list --format json`.
type Pane struct {
	WindowID    int    `json:"window_id"`
	TabID       int    `json:"tab_id"`
	PaneID      int    `json:"pane_id"`
	Workspace   string `json:"workspace"`
	Size        Size   `json:"size"`
	Title       string `json:"title"`
	Cwd         string `json:"cwd"`
	CursorX     int    `json:"cursor_x"`
	CursorY     int    `json:"cursor_y"`
	LeftCol     *int   `json:"left_col"`
	TopRow      *int   `json:"top_row"`
	TabTitle    string `json:"tab_title"`
	WindowTitle string `json:"window_title"`
	IsActive    bool   `json:"is_active"`
	IsZoomed    bool   `json:"is_zoomed"`
	TTYName     string `json:"tty_name"`
}

// Size is a pane size in cells.
type Size struct {
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

func (a *Adapter) list(ctx context.Context) ([]Pane, error) {
	out, err := a.cli(ctx, nil, "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var ps []Pane
	if err := json.Unmarshal(out, &ps); err != nil {
		return nil, fmt.Errorf("wezterm list: %w", err)
	}
	return ps, nil
}

// cwdPath turns WezTerm's file://host/path cwd into a path.
func cwdPath(s string) string {
	if !strings.HasPrefix(s, "file://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		return strings.TrimPrefix(s, "file://")
	}
	p := u.Path
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// Snapshot implements ports.Terminal: one `cli list` call. Split trees are rebuilt from pane
// geometry (left_col/top_row, WezTerm ≥ 20230320); without geometry a tab is a flat node.
// `cli list` does not say which tab is selected or which window has focus.
func (a *Adapter) Snapshot(ctx context.Context) (model.TerminalState, error) {
	ps, err := a.list(ctx)
	if err != nil {
		return model.TerminalState{App: "wezterm"}, err
	}
	return ToModel(ps), nil
}

// ToModel groups panes into windows and tabs (in list order).
func ToModel(ps []Pane) model.TerminalState {
	st := model.TerminalState{App: "wezterm"}
	winIdx := map[int]int{}
	tabIdx := map[[2]int]int{}
	tabPanes := map[[2]int][]Pane{}
	for _, p := range ps {
		wi, ok := winIdx[p.WindowID]
		if !ok {
			wi = len(st.Windows)
			winIdx[p.WindowID] = wi
			st.Windows = append(st.Windows, model.Window{ID: strconv.Itoa(p.WindowID)})
		}
		k := [2]int{p.WindowID, p.TabID}
		if _, ok := tabIdx[k]; !ok {
			w := &st.Windows[wi]
			tabIdx[k] = len(w.Tabs)
			w.Tabs = append(w.Tabs, model.Tab{ID: strconv.Itoa(p.TabID), TitleOverride: p.TabTitle})
		}
		tabPanes[k] = append(tabPanes[k], p)
	}
	for k, panes := range tabPanes {
		t := &st.Windows[winIdx[k[0]]].Tabs[tabIdx[k]]
		var leaves []*model.SplitNode
		for _, p := range panes {
			s := &model.TermSession{ID: strconv.Itoa(p.PaneID), AutoName: p.Title, Cols: p.Size.Cols, Rows: p.Size.Rows,
				TTY: p.TTYName, Cwd: cwdPath(p.Cwd)}
			if p.IsActive {
				t.ActiveSession = s.ID
			}
			leaves = append(leaves, &model.SplitNode{Session: s})
		}
		t.Root = GeometryTree(panes, leaves)
	}
	return st
}

type rect struct {
	l, t, w, h int
	n          *model.SplitNode
}

// GeometryTree rebuilds a split tree from pane rectangles by guillotine cuts: first a
// column boundary that no pane crosses (side by side, Vertical), else a row boundary.
func GeometryTree(ps []Pane, leaves []*model.SplitNode) *model.SplitNode {
	if len(leaves) == 1 {
		return leaves[0]
	}
	rs := make([]rect, 0, len(ps))
	for i, p := range ps {
		if p.LeftCol == nil || p.TopRow == nil || p.IsZoomed {
			return &model.SplitNode{Children: leaves}
		}
		rs = append(rs, rect{*p.LeftCol, *p.TopRow, p.Size.Cols, p.Size.Rows, leaves[i]})
	}
	if n := cut(rs, 0); n != nil {
		return n
	}
	return &model.SplitNode{Children: leaves}
}

func cut(rs []rect, depth int) *model.SplitNode {
	if len(rs) == 1 {
		return rs[0].n
	}
	if depth > 64 {
		return nil
	}
	for _, vertical := range []bool{true, false} {
		pos := func(r rect) (int, int) {
			if vertical {
				return r.l, r.l + r.w
			}
			return r.t, r.t + r.h
		}
		sorted := append([]rect(nil), rs...)
		sort.SliceStable(sorted, func(i, j int) bool { a, _ := pos(sorted[i]); b, _ := pos(sorted[j]); return a < b })
		// sweep: a boundary after the first k panes where every later pane starts at or
		// beyond the furthest end so far.
		var groups [][]rect
		start, end := 0, -1
		for i, r := range sorted {
			s, e := pos(r)
			if i > start && s >= end {
				groups = append(groups, sorted[start:i])
				start = i
			}
			if e > end || i == start {
				end = max(end, e)
			}
		}
		groups = append(groups, sorted[start:])
		if len(groups) < 2 {
			continue
		}
		out := &model.SplitNode{Vertical: vertical}
		for _, g := range groups {
			c := cut(g, depth+1)
			if c == nil {
				return nil
			}
			if c.Session == nil && c.Vertical == vertical {
				out.Children = append(out.Children, c.Children...)
			} else {
				out.Children = append(out.Children, c)
			}
		}
		return out
	}
	return nil
}

// ---------------------------------------------------------------- input / scrollback

// SendText implements ports.Terminal: the text is typed (not pasted) via stdin, so text
// that starts with "-" is never read as an option.
func (a *Adapter) SendText(ctx context.Context, sessionRef, text string) error {
	_, err := a.cli(ctx, []byte(text), "send-text", "--pane-id", sessionRef, "--no-paste")
	return err
}

// LineCount implements ports.ScrollReader: a hash of the visible screen (wezterm cli has
// no line counter).
func (a *Adapter) LineCount(ctx context.Context, sessionRef string) (string, error) {
	out, err := a.cli(ctx, nil, "get-text", "--pane-id", sessionRef)
	if err != nil {
		return "", err
	}
	h := fnv.New64a()
	_, _ = h.Write(out)
	return fmt.Sprintf("screen:%016x", h.Sum64()), nil
}

// Lines implements ports.ScrollReader: the last n lines of scrollback + screen.
func (a *Adapter) Lines(ctx context.Context, sessionRef string, n int) (string, error) {
	if n <= 0 {
		return "", nil
	}
	out, err := a.cli(ctx, nil, "get-text", "--pane-id", sessionRef, "--start-line", strconv.Itoa(-n))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n"), nil
}

// Subscribe implements ports.Terminal. WezTerm has no push notifications for cli clients:
// this reports "connected" and then waits for ctx without polling; the daemon re-snapshots
// on shell/Claude/tmux events and on its scrollback ticks.
func (a *Adapter) Subscribe(ctx context.Context, fn func(ports.Event)) error {
	fn(ports.Event{Kind: "connected"})
	<-ctx.Done()
	return ctx.Err()
}

// ---------------------------------------------------------------- Apply

// Apply implements ports.Terminal. Every action fails soft; the joined errors are returned.
func (a *Adapter) Apply(ctx context.Context, acts []restore.TerminalAction) error {
	_, err := a.ApplyRefs(ctx, acts)
	return err
}

// ApplyRefs is Apply that also returns the mapping from plan refs to live WezTerm ids.
func (a *Adapter) ApplyRefs(ctx context.Context, acts []restore.TerminalAction) (map[string]string, error) {
	ids := map[string]string{}
	var errs []error
	id := func(ref string) (string, error) {
		if v := ids[ref]; v != "" {
			return v, nil
		}
		return "", fmt.Errorf("unknown reference %q (creation failed?)", ref)
	}
	// where finds window and tab of a new pane (one list call per created window/tab).
	where := func(pane string) (string, string, error) {
		ps, err := a.list(ctx)
		if err != nil {
			return "", "", err
		}
		for _, p := range ps {
			if strconv.Itoa(p.PaneID) == pane {
				return strconv.Itoa(p.WindowID), strconv.Itoa(p.TabID), nil
			}
		}
		return "", "", fmt.Errorf("pane %s not found after spawn", pane)
	}
	spawned := func(out []byte, err error) (string, error) {
		if err != nil {
			return "", err
		}
		s := strings.TrimSpace(string(out))
		if _, err := strconv.Atoi(s); err != nil {
			return "", fmt.Errorf("unexpected pane id %q", s)
		}
		return s, nil
	}
	withCmd := func(args []string, cmd []string) []string {
		if len(cmd) > 0 {
			args = append(append(args, "--"), cmd...)
		}
		return args
	}
	do := func(act restore.TerminalAction) error {
		switch act.Kind {
		case restore.TAKeep:
			if ref := firstNonEmpty(act.Ref, act.Session); ref != "" && act.LiveID != "" {
				ids[ref] = act.LiveID
			}
			return nil
		case restore.TAWindow:
			p, err := spawned(a.cli(ctx, nil, withCmd([]string{"spawn", "--new-window"}, act.Command)...))
			if err != nil {
				return err
			}
			ids[act.Session] = p
			w, t, err := where(p)
			if err != nil {
				return err
			}
			ids[act.Ref], ids[act.Tab] = w, t
			return nil // wezterm cli cannot place or size GUI windows
		case restore.TATab:
			w, err := id(act.Window)
			if err != nil {
				return err
			}
			p, err := spawned(a.cli(ctx, nil, withCmd([]string{"spawn", "--window-id", w}, act.Command)...))
			if err != nil {
				return err
			}
			ids[act.Session] = p
			_, t, err := where(p)
			if err != nil {
				return err
			}
			ids[act.Ref] = t
			return nil
		case restore.TASplit:
			of, err := id(act.Of)
			if err != nil {
				return err
			}
			dir := map[[2]bool]string{{true, false}: "--right", {true, true}: "--left", {false, false}: "--bottom", {false, true}: "--top"}[[2]bool{act.Vertical, act.Before}]
			p, err := spawned(a.cli(ctx, nil, withCmd([]string{"split-pane", "--pane-id", of, dir}, act.Command)...))
			if err != nil {
				return err
			}
			ids[act.Session] = p
			return nil
		case restore.TALayout, restore.TASessionProps, restore.TAWindowFrame:
			return nil // split sizes come out even; no per-pane names/colours/frames in wezterm cli
		case restore.TATabTitle:
			t, err := id(act.Tab)
			if err != nil {
				return err
			}
			_, err = a.cli(ctx, nil, "set-tab-title", "--tab-id", t, act.Title)
			return err
		case restore.TAWindowTitle:
			w, err := id(act.Window)
			if err != nil {
				return err
			}
			_, err = a.cli(ctx, nil, "set-window-title", "--window-id", w, act.Title)
			return err
		case restore.TASelectTab:
			t, err := id(act.Tab)
			if err != nil {
				return err
			}
			_, err = a.cli(ctx, nil, "activate-tab", "--tab-id", t)
			return err
		case restore.TAFocus:
			p, err := id(act.Session)
			if err != nil {
				return err
			}
			_, err = a.cli(ctx, nil, "activate-pane", "--pane-id", p)
			return err
		}
		return fmt.Errorf("unknown terminal action kind %q", act.Kind)
	}
	for _, act := range acts {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if err := do(act); err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", act.Kind, firstNonEmpty(act.Ref, act.Session, act.Tab), err))
		}
	}
	return ids, errors.Join(errs...)
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
