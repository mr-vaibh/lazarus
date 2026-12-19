package kitty

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// Options configures an Adapter.
type Options struct {
	// Addr is a fixed kitty address (KITTY_LISTEN_ON form: unix:/path, unix:@name, tcp:h:p).
	Addr string
	// Discover returns candidate addresses, best first, when Addr is empty or unreachable
	// (e.g. sockets derived from kitty.conf's listen_on).
	Discover func() []string
	// TTYOf maps a window's child pid to its tty path (used to tie windows to pane records).
	TTYOf  func(pid int) string
	Logger *slog.Logger
}

// Adapter implements ports.Terminal and ports.ScrollReader for kitty.
type Adapter struct {
	o   Options
	log *slog.Logger

	mu   sync.Mutex
	addr string // last address that answered
}

var (
	_ ports.Terminal     = (*Adapter)(nil)
	_ ports.ScrollReader = (*Adapter)(nil)
)

// New returns an Adapter; it connects per command.
func New(o Options) *Adapter {
	l := o.Logger
	if l == nil {
		l = slog.Default()
	}
	return &Adapter{o: o, log: l}
}

// Name implements ports.Terminal.
func (a *Adapter) Name() string { return "kitty" }

// candidates returns the cached and fixed addresses; discovered ones are only computed
// when those fail (Discover may scan the filesystem).
func (a *Adapter) candidates() []string {
	var c []string
	a.mu.Lock()
	if a.addr != "" {
		c = append(c, a.addr)
	}
	a.mu.Unlock()
	if a.o.Addr != "" {
		c = append(c, a.o.Addr)
	}
	return c
}

func probe(ctx context.Context, addr string) error {
	n, p, err := dialAddr(addr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, n, p)
	if err != nil {
		return err
	}
	return c.Close()
}

// resolve returns the first candidate address that accepts connections.
func (a *Adapter) resolve(ctx context.Context) (string, error) {
	var errs []error
	seen := map[string]bool{}
	try := func(cands []string) (string, bool) {
		for _, c := range cands {
			if seen[c] {
				continue
			}
			seen[c] = true
			if err := probe(ctx, c); err != nil {
				errs = append(errs, err)
				continue
			}
			a.mu.Lock()
			a.addr = c
			a.mu.Unlock()
			return c, true
		}
		return "", false
	}
	if c, ok := try(a.candidates()); ok {
		return c, nil
	}
	if a.o.Discover != nil {
		if c, ok := try(a.o.Discover()); ok {
			return c, nil
		}
	}
	if len(errs) == 0 {
		return "", errors.New("kitty: no remote-control socket found (set allow_remote_control and listen_on in kitty.conf)")
	}
	return "", fmt.Errorf("kitty: no reachable socket: %w", errors.Join(errs...))
}

// Addr returns the address in use (resolving it if needed).
func (a *Adapter) Addr(ctx context.Context) (string, error) { return a.resolve(ctx) }

func (a *Adapter) rc(ctx context.Context, cmd string, payload any) (json.RawMessage, error) {
	addr, err := a.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return call(ctx, addr, cmd, payload)
}

// Available reports whether a kitty remote-control socket accepts connections.
func (a *Adapter) Available(ctx context.Context) bool {
	_, err := a.resolve(ctx)
	return err == nil
}

// ---------------------------------------------------------------- ls

type lsOSWindow struct {
	ID        int     `json:"id"`
	IsFocused bool    `json:"is_focused"`
	IsActive  bool    `json:"is_active"`
	Tabs      []lsTab `json:"tabs"`
}

type lsTab struct {
	ID          int             `json:"id"`
	IsFocused   bool            `json:"is_focused"`
	IsActive    bool            `json:"is_active"`
	Title       string          `json:"title"`
	Layout      string          `json:"layout"`
	LayoutState json.RawMessage `json:"layout_state"`
	Windows     []lsWindow      `json:"windows"`
	Groups      []lsGroup       `json:"groups"`
}

type lsGroup struct {
	ID      int   `json:"id"`
	Windows []int `json:"windows"`
}

type lsProc struct {
	PID     int      `json:"pid"`
	Cmdline []string `json:"cmdline"`
	Cwd     string   `json:"cwd"`
}

type lsWindow struct {
	ID         int               `json:"id"`
	IsFocused  bool              `json:"is_focused"`
	IsActive   bool              `json:"is_active"`
	Title      string            `json:"title"`
	PID        int               `json:"pid"`
	Cwd        string            `json:"cwd"`
	Cmdline    []string          `json:"cmdline"`
	Env        map[string]string `json:"env"`
	UserVars   map[string]string `json:"user_vars"`
	Foreground []lsProc          `json:"foreground_processes"`
	AtPrompt   bool              `json:"at_prompt"`
	Columns    int               `json:"columns"`
	Lines      int               `json:"lines"`
}

func (a *Adapter) ls(ctx context.Context, payload any) ([]lsOSWindow, error) {
	d, err := a.rc(ctx, "ls", payload)
	if err != nil {
		return nil, err
	}
	return ParseLS([]byte(dataString(d)))
}

// ParseLS decodes the JSON of `kitty @ ls`.
func ParseLS(b []byte) ([]lsOSWindow, error) {
	var out []lsOSWindow
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("kitty ls: %w", err)
	}
	return out, nil
}

// UserVarPane is the kitty user variable Lazarus sets on windows it launches.
const UserVarPane = "lazarus_pane"

func paneUUID(w lsWindow) string {
	if u := w.UserVars[UserVarPane]; u != "" {
		return u
	}
	if u := w.Env["LAZARUS_PANE_UUID"]; u != "" {
		return u
	}
	for i := 0; i+2 < len(w.Cmdline); i++ {
		if w.Cmdline[i+1] == "pane-exec" && strings.HasSuffix(w.Cmdline[i], "lazarus") {
			return w.Cmdline[i+2]
		}
	}
	return ""
}

// Snapshot implements ports.Terminal: one `ls` round trip.
func (a *Adapter) Snapshot(ctx context.Context) (model.TerminalState, error) {
	st := model.TerminalState{App: "kitty"}
	oss, err := a.ls(ctx, map[string]any{})
	if err != nil {
		return st, err
	}
	return a.toModel(oss), nil
}

func (a *Adapter) toModel(oss []lsOSWindow) model.TerminalState {
	st := model.TerminalState{App: "kitty"}
	for _, ow := range oss {
		w := model.Window{ID: strconv.Itoa(ow.ID)}
		for _, t := range ow.Tabs {
			tab := model.Tab{ID: strconv.Itoa(t.ID), Layout: t.Layout}
			sess := map[int]*model.TermSession{}
			var order []int
			var activeTitle string
			for _, kw := range t.Windows {
				s := &model.TermSession{ID: strconv.Itoa(kw.ID), AutoName: kw.Title, Cols: kw.Columns, Rows: kw.Lines,
					Cwd: kw.Cwd, PaneUUID: paneUUID(kw)}
				if a.o.TTYOf != nil && kw.PID > 0 {
					s.TTY = a.o.TTYOf(kw.PID)
				}
				sess[kw.ID] = s
				order = append(order, kw.ID)
				if kw.IsActive {
					tab.ActiveSession = s.ID
					activeTitle = kw.Title
				}
			}
			tab.Root = BuildTree(t, sess, order)
			if tab.Root == nil {
				continue
			}
			// The default tab title is the active window's title; anything else was set by hand.
			if t.Title != "" && activeTitle != "" && t.Title != activeTitle {
				tab.TitleOverride = t.Title
			}
			if t.IsActive {
				w.SelectedTab = len(w.Tabs)
			}
			w.Tabs = append(w.Tabs, tab)
		}
		if len(w.Tabs) == 0 {
			continue
		}
		if ow.IsFocused || (st.FocusedWindow == "" && ow.IsActive) {
			st.FocusedWindow = w.ID
		}
		st.Windows = append(st.Windows, w)
	}
	return st
}

// BuildTree turns a kitty tab into a split tree. Each window group (a window plus its
// overlays) is one leaf, represented by its first window. For the "splits" layout the
// layout_state "pairs" tree is used; other layouts are mapped to their shape
// (tall/fat: main + stack, horizontal/vertical: one row/column, others: flat).
func BuildTree(t lsTab, sess map[int]*model.TermSession, order []int) *model.SplitNode {
	leafOf := map[int]*model.SplitNode{} // group id (and window id) → leaf
	var leaves []*model.SplitNode
	used := map[int]bool{}
	for _, g := range t.Groups {
		for _, wid := range g.Windows {
			if s := sess[wid]; s != nil {
				n := &model.SplitNode{Session: s}
				leafOf[g.ID] = n
				leaves = append(leaves, n)
				for _, x := range g.Windows {
					used[x] = true
				}
				break
			}
		}
	}
	if len(t.Groups) == 0 {
		for _, wid := range order {
			n := &model.SplitNode{Session: sess[wid]}
			leafOf[wid] = n
			leaves = append(leaves, n)
			used[wid] = true
		}
	}
	for _, wid := range order { // windows not in any group (older kitty)
		if !used[wid] {
			n := &model.SplitNode{Session: sess[wid]}
			leafOf[wid] = n
			leaves = append(leaves, n)
		}
	}
	switch len(leaves) {
	case 0:
		return nil
	case 1:
		return leaves[0]
	}
	if t.Layout == "splits" && len(t.LayoutState) > 0 {
		var ls struct {
			Pairs json.RawMessage `json:"pairs"`
		}
		if json.Unmarshal(t.LayoutState, &ls) == nil && len(ls.Pairs) > 0 {
			seen := map[*model.SplitNode]bool{}
			if n := pairTree(ls.Pairs, leafOf, seen, 0); n != nil && len(seen) == len(leaves) {
				return n
			}
		}
	}
	switch t.Layout {
	case "tall":
		return &model.SplitNode{Vertical: true, Children: []*model.SplitNode{leaves[0], column(leaves[1:], false)}}
	case "fat":
		return &model.SplitNode{Children: []*model.SplitNode{leaves[0], column(leaves[1:], true)}}
	case "horizontal", "grid":
		return &model.SplitNode{Vertical: true, Children: leaves}
	}
	return &model.SplitNode{Children: leaves} // vertical, stack and unknown layouts
}

func column(ns []*model.SplitNode, vertical bool) *model.SplitNode {
	if len(ns) == 1 {
		return ns[0]
	}
	return &model.SplitNode{Vertical: vertical, Children: ns}
}

// pairTree decodes a kitty Splits pair: {"horizontal": bool, "bias": f, "one": id|pair,
// "two": id|pair}. horizontal means the two halves sit side by side (a vertical divider).
func pairTree(raw json.RawMessage, leafOf map[int]*model.SplitNode, seen map[*model.SplitNode]bool, depth int) *model.SplitNode {
	if depth > 64 || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var id int
	if json.Unmarshal(raw, &id) == nil {
		n := leafOf[id]
		if n == nil || seen[n] {
			return nil
		}
		seen[n] = true
		return n
	}
	var p struct {
		Horizontal *bool           `json:"horizontal"`
		One        json.RawMessage `json:"one"`
		Two        json.RawMessage `json:"two"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	one := pairTree(p.One, leafOf, seen, depth+1)
	two := pairTree(p.Two, leafOf, seen, depth+1)
	switch {
	case one == nil:
		return two
	case two == nil:
		return one
	}
	vert := p.Horizontal == nil || *p.Horizontal // kitty's default pair is horizontal
	out := &model.SplitNode{Vertical: vert}
	for _, c := range []*model.SplitNode{one, two} {
		if c.Session == nil && c.Vertical == vert {
			out.Children = append(out.Children, c.Children...) // flatten same-direction chains
		} else {
			out.Children = append(out.Children, c)
		}
	}
	return out
}

// ---------------------------------------------------------------- input / scrollback

func match(id string) string { return "id:" + id }

// SendText implements ports.Terminal (base64 so any byte goes through unchanged).
func (a *Adapter) SendText(ctx context.Context, sessionRef, text string) error {
	_, err := a.rc(ctx, "send-text", map[string]any{"match": match(sessionRef),
		"data": "base64:" + base64.StdEncoding.EncodeToString([]byte(text))})
	return err
}

func (a *Adapter) getText(ctx context.Context, id, extent string) (string, error) {
	d, err := a.rc(ctx, "get-text", map[string]any{"match": match(id), "extent": extent, "ansi": false})
	if err != nil {
		return "", err
	}
	return dataString(d), nil
}

// LineCount implements ports.ScrollReader. kitty exposes no line counter, so the
// signature is a hash of the visible screen (one small get-text round trip).
func (a *Adapter) LineCount(ctx context.Context, sessionRef string) (string, error) {
	s, err := a.getText(ctx, sessionRef, "screen")
	if err != nil {
		return "", err
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return fmt.Sprintf("screen:%016x", h.Sum64()), nil
}

// Lines implements ports.ScrollReader: the last n lines of scrollback + screen.
func (a *Adapter) Lines(ctx context.Context, sessionRef string, n int) (string, error) {
	if n <= 0 {
		return "", nil
	}
	s, err := a.getText(ctx, sessionRef, "all")
	if err != nil {
		return "", err
	}
	return lastLines(s, n), nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ---------------------------------------------------------------- Subscribe

// Subscribe implements ports.Terminal. kitty has no push notifications, so nothing is
// polled here: the daemon re-snapshots kitty whenever a shell/Claude/tmux event arrives and
// on its scrollback ticks. To notice kitty quitting without polling, Subscribe keeps one idle
// connection open to the socket and returns when kitty closes it (or when ctx ends).
func (a *Adapter) Subscribe(ctx context.Context, fn func(ports.Event)) error {
	addr, err := a.resolve(ctx)
	if err != nil {
		return err
	}
	network, p, err := dialAddr(addr)
	if err != nil {
		return err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, network, p)
	if err != nil {
		return fmt.Errorf("kitty: connect %s: %w", addr, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer func() { _ = c.Close() }()
	fn(ports.Event{Kind: "connected"})
	var b [256]byte
	for {
		if _, err := c.Read(b[:]); err != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// The idle connection was closed: kitty quit, or this kitty closes idle peers.
	if probe(ctx, addr) == nil {
		<-ctx.Done() // still running: no exit detection possible, wait quietly
		return ctx.Err()
	}
	fn(ports.Event{Kind: "disconnected"})
	return errors.New("kitty: socket closed")
}
