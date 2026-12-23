package iterm2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// Options configures an Adapter.
type Options struct {
	SocketPath string       // default DefaultSocketPath()
	AppName    string       // default "Lazarus"
	Cookie     CookieFunc   // default: env cookie, then osascript
	Logger     *slog.Logger // default slog.Default()
}

// Adapter implements ports.Terminal and ports.ScrollReader for iTerm2. It keeps one long-lived
// connection (each connection costs a single-use cookie) and redials after it drops.
type Adapter struct {
	opts DialOptions
	log  *slog.Logger

	mu sync.Mutex
	c  *Conn

	// Test hooks.
	record      func(*pb.ClientOriginatedMessage, *pb.ServerOriginatedMessage)
	onlyWindows map[string]bool // when set, Snapshot ignores every other window
}

var (
	_ ports.Terminal     = (*Adapter)(nil)
	_ ports.ScrollReader = (*Adapter)(nil)
)

// New returns an Adapter. It does not connect until first use.
func New(o Options) *Adapter {
	l := o.Logger
	if l == nil {
		l = slog.Default()
	}
	return &Adapter{opts: DialOptions{SocketPath: o.SocketPath, AppName: o.AppName, Cookie: o.Cookie}, log: l}
}

// Name implements ports.Terminal.
func (a *Adapter) Name() string { return "iterm2" }

// Available reports whether iTerm2's API socket accepts connections. It never runs AppleScript.
func (a *Adapter) Available(ctx context.Context) bool {
	p := a.opts.SocketPath
	if p == "" {
		p = DefaultSocketPath()
	}
	return probeSocket(ctx, p) == nil
}

// Conn returns the live connection, dialing (and fetching a fresh cookie) if needed.
func (a *Adapter) Conn(ctx context.Context) (*Conn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.c != nil && a.c.Err() == nil {
		return a.c, nil
	}
	c, err := Dial(ctx, a.opts)
	if err != nil {
		return nil, err
	}
	if a.record != nil {
		c.setRecorder(a.record)
	}
	a.c = c
	return c, nil
}

// Close closes the connection, if any.
func (a *Adapter) Close() error {
	a.mu.Lock()
	c := a.c
	a.c = nil
	a.mu.Unlock()
	if c != nil {
		return c.Close()
	}
	return nil
}

// SendText implements ports.Terminal: text is typed into the session as input.
func (a *Adapter) SendText(ctx context.Context, sessionRef, text string) error {
	c, err := a.Conn(ctx)
	if err != nil {
		return err
	}
	return c.SendText(ctx, sessionRef, text)
}

// ---------------------------------------------------------------- Snapshot

var sessionVarNames = []string{"tty", "path", "autoNameFormat", "autoName", "profileName", "terminalIconName", "triggerName", "tmuxRole"}
var sessionProfileKeys = []string{"Badge Text", "Normal Font", "Use Separate Colors for Light and Dark Mode",
	"Use Tab Color", "Tab Color", "Use Tab Color (Dark)", "Tab Color (Dark)", "Use Tab Color (Light)", "Tab Color (Light)"}

// jsonTrue accepts true or a non-zero number (iTerm2 returns booleans from plists as 0/1).
func jsonTrue(raw json.RawMessage) bool {
	var x any
	if json.Unmarshal(raw, &x) != nil {
		return false
	}
	switch v := x.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	}
	return false
}

// parallel runs fns with bounded concurrency; requests are pipelined over the one connection.
func parallel(fns []func()) {
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, f := range fns {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			f()
		}()
	}
	wg.Wait()
}

// Snapshot implements ports.Terminal.
func (a *Adapter) Snapshot(ctx context.Context) (model.TerminalState, error) {
	st := model.TerminalState{App: "iterm2"}
	c, err := a.Conn(ctx)
	if err != nil {
		return st, err
	}
	var ls *pb.ListSessionsResponse
	var fr *pb.FocusResponse
	var lsErr, frErr error
	parallel([]func(){
		func() { ls, lsErr = c.ListSessions(ctx) },
		func() { fr, frErr = c.Focus(ctx) },
	})
	if lsErr != nil {
		return st, lsErr
	}
	if frErr != nil {
		a.log.Warn("iterm2: focus state unavailable", "err", frErr)
	}

	// Focus state: key window, selected tab per window, active session per tab.
	selTabs, activeSess := map[string]bool{}, map[string]bool{}
	var keyWin, curWin string
	for _, n := range fr.GetNotifications() {
		if w := n.GetWindow(); w != nil {
			switch w.GetWindowStatus() {
			case pb.FocusChangedNotification_Window_TERMINAL_WINDOW_BECAME_KEY:
				keyWin = w.GetWindowId()
			case pb.FocusChangedNotification_Window_TERMINAL_WINDOW_IS_CURRENT:
				curWin = w.GetWindowId()
			}
		}
		if t := n.GetSelectedTab(); t != "" {
			selTabs[t] = true
		}
		if s := n.GetSession(); s != "" {
			activeSess[s] = true
		}
	}
	if keyWin == "" {
		keyWin = curWin
	}

	var fns []func()
	for _, pw := range ls.GetWindows() {
		if a.onlyWindows != nil && !a.onlyWindows[pw.GetWindowId()] {
			continue
		}
		f := pw.GetFrame()
		w := model.Window{
			ID:     pw.GetWindowId(),
			Number: int(pw.GetNumber()),
			Frame: model.Rect{X: float64(f.GetOrigin().GetX()), Y: float64(f.GetOrigin().GetY()),
				W: float64(f.GetSize().GetWidth()), H: float64(f.GetSize().GetHeight())},
		}
		for ti, pt := range pw.GetTabs() {
			t := model.Tab{ID: pt.GetTabId(), TmuxCC: pt.GetTmuxConnectionId() != "", Root: convTree(pt.GetRoot())}
			if t.Root == nil {
				t.Root = &model.SplitNode{}
			}
			for _, l := range t.Root.Leaves() {
				if activeSess[l.ID] {
					t.ActiveSession = l.ID
				}
			}
			if selTabs[t.ID] {
				w.SelectedTab = ti
			}
			w.Tabs = append(w.Tabs, t)
		}
		if w.ID == keyWin {
			st.FocusedWindow = w.ID
		}
		st.Windows = append(st.Windows, w)
	}

	// Details, all pipelined. Each goroutine writes only its own object.
	for wi := range st.Windows {
		w := &st.Windows[wi]
		fns = append(fns, func() {
			v, err := c.Variables(ctx, "window", w.ID, "titleOverrideFormat")
			if err != nil {
				a.log.Debug("iterm2: window variables", "window", w.ID, "err", err)
				return
			}
			w.TitleOverride, _ = v["titleOverrideFormat"].(string)
		}, func() {
			js, err := c.GetProperty(ctx, w.ID, "", "fullscreen")
			if err != nil {
				a.log.Debug("iterm2: fullscreen", "window", w.ID, "err", err)
				return
			}
			w.Fullscreen = strings.TrimSpace(js) == "true"
		})
		for ti := range w.Tabs {
			t := &w.Tabs[ti]
			fns = append(fns, func() {
				v, err := c.Variables(ctx, "tab", t.ID, "titleOverrideFormat")
				if err != nil {
					a.log.Debug("iterm2: tab variables", "tab", t.ID, "err", err)
					return
				}
				t.TitleOverride, _ = v["titleOverrideFormat"].(string)
			})
			for _, s := range t.Root.Leaves() {
				fns = append(fns, func() {
					v, err := c.Variables(ctx, "session", s.ID, sessionVarNames...)
					if err != nil {
						a.log.Debug("iterm2: session variables", "session", s.ID, "err", err)
						return
					}
					applySessionVars(s, v)
				}, func() {
					p, err := c.GetProfileProperties(ctx, s.ID, sessionProfileKeys...)
					if err != nil {
						a.log.Debug("iterm2: session profile", "session", s.ID, "err", err)
						return
					}
					applySessionProfile(s, p)
				})
			}
		}
	}
	parallel(fns)
	return st, nil
}

func str(v map[string]any, k string) string { s, _ := v[k].(string); return s }

func applySessionVars(s *model.TermSession, v map[string]any) {
	s.TTY = str(v, "tty")
	s.Cwd = str(v, "path")
	s.AutoName = str(v, "autoName")
	s.Profile = str(v, "profileName")
	s.TmuxCC = str(v, "tmuxRole") == "gateway"
	f := str(v, "autoNameFormat")
	// autoNameFormat starts as the profile name; anything else was set by hand, unless it is
	// what a program (OSC 1) or a trigger put there.
	if f != "" && f != s.Profile && f != str(v, "terminalIconName") && f != str(v, "triggerName") {
		s.NameOverride = f
	}
}

func applySessionProfile(s *model.TermSession, p map[string]json.RawMessage) {
	var badge string
	if json.Unmarshal(p["Badge Text"], &badge) == nil {
		s.Badge = badge
	}
	// With separate light/dark colours the mode-specific keys are the ones shown.
	suffixes := []string{""}
	if jsonTrue(p["Use Separate Colors for Light and Dark Mode"]) {
		suffixes = []string{" (Dark)", " (Light)", ""}
	}
	for _, sfx := range suffixes {
		if jsonTrue(p["Use Tab Color"+sfx]) {
			if s.TabColor = colorHex(p["Tab Color"+sfx]); s.TabColor != "" {
				break
			}
		}
	}
	var font string
	if json.Unmarshal(p["Normal Font"], &font) == nil {
		if i := strings.LastIndexByte(font, ' '); i > 0 {
			if f, err := strconv.ParseFloat(font[i+1:], 64); err == nil {
				s.FontSize = f
			}
		}
	}
}

type itColor struct {
	R, G, B, A float64
	Space      string
}

func (c *itColor) UnmarshalJSON(b []byte) error {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	f := func(k string) float64 { x, _ := m[k].(float64); return x }
	c.R, c.G, c.B, c.A = f("Red Component"), f("Green Component"), f("Blue Component"), f("Alpha Component")
	c.Space, _ = m["Color Space"].(string)
	return nil
}

func colorHex(raw json.RawMessage) string {
	var c itColor
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return ""
	}
	b := func(x float64) int { return int(math.Round(math.Max(0, math.Min(1, x)) * 255)) }
	return fmt.Sprintf("#%02x%02x%02x", b(c.R), b(c.G), b(c.B))
}

func colorJSON(hex string) (map[string]any, error) {
	h := strings.TrimPrefix(hex, "#")
	if len(h) != 6 {
		return nil, fmt.Errorf("bad colour %q", hex)
	}
	n, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return nil, fmt.Errorf("bad colour %q", hex)
	}
	return map[string]any{
		"Red Component":   float64(n>>16&0xff) / 255,
		"Green Component": float64(n>>8&0xff) / 255,
		"Blue Component":  float64(n&0xff) / 255,
		"Alpha Component": 1.0,
		"Color Space":     "sRGB",
	}, nil
}

// convTree converts iTerm2's split tree. Nodes with a single child collapse into that child.
func convTree(n *pb.SplitTreeNode) *model.SplitNode {
	if n == nil {
		return nil
	}
	out := &model.SplitNode{Vertical: n.GetVertical()}
	for _, l := range n.GetLinks() {
		if s := l.GetSession(); s != nil {
			out.Children = append(out.Children, &model.SplitNode{Session: &model.TermSession{
				ID: s.GetUniqueIdentifier(), Cols: int(s.GetGridSize().GetWidth()), Rows: int(s.GetGridSize().GetHeight())}})
		} else if c := convTree(l.GetNode()); c != nil {
			out.Children = append(out.Children, c)
		}
	}
	switch len(out.Children) {
	case 0:
		return nil
	case 1:
		return out.Children[0]
	}
	return out
}

// ---------------------------------------------------------------- Apply

var safeArg = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if safeArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

// commandProps makes the new session run argv instead of the profile's login shell.
func commandProps(argv []string) []*pb.ProfileProperty {
	if len(argv) == 0 {
		return nil
	}
	js := func(s string) *string { b, _ := json.Marshal(s); return proto.String(string(b)) }
	return []*pb.ProfileProperty{
		{Key: proto.String("Custom Command"), JsonValue: js("Yes")},
		{Key: proto.String("Command"), JsonValue: js(shellJoin(argv))},
	}
}

type applier struct {
	a       *Adapter
	c       *Conn
	ids     map[string]string // plan ref → live id
	profile map[string]string // session ref → profile name to create it with
	errs    []error
}

func (p *applier) fail(act restore.TerminalAction, err error) {
	err = fmt.Errorf("%s %s: %w", act.Kind, firstNonEmpty(act.Desc, act.Ref, act.Session, act.Tab, act.Window), err)
	p.a.log.Warn("iterm2: restore action failed", "err", err)
	p.errs = append(p.errs, err)
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func (p *applier) id(ref string) (string, error) {
	if ref == "" {
		return "", errors.New("missing reference")
	}
	if v, ok := p.ids[ref]; ok && v != "" {
		return v, nil
	}
	return "", fmt.Errorf("unknown reference %q (creation failed?)", ref)
}

// Apply implements ports.Terminal. Every action fails soft; the joined errors are returned.
func (a *Adapter) Apply(ctx context.Context, acts []restore.TerminalAction) error {
	_, err := a.ApplyRefs(ctx, acts)
	return err
}

// ApplyRefs is Apply that also returns the mapping from plan refs (w1, t1, s1, and TAKeep
// pane UUIDs) to the live iTerm2 ids it created or kept.
func (a *Adapter) ApplyRefs(ctx context.Context, acts []restore.TerminalAction) (map[string]string, error) {
	if len(acts) == 0 {
		return map[string]string{}, nil
	}
	c, err := a.Conn(ctx)
	if err != nil {
		return nil, err
	}
	p := &applier{a: a, c: c, ids: map[string]string{}, profile: map[string]string{}}
	lastFocus := -1
	for i, act := range acts {
		if act.Kind == restore.TASessionProps && act.Props != nil && act.Props.Profile != "" {
			p.profile[act.Session] = act.Props.Profile
		}
		if act.Kind == restore.TAFocus {
			lastFocus = i
		}
	}
	for i, act := range acts {
		if ctx.Err() != nil {
			p.errs = append(p.errs, ctx.Err())
			break
		}
		if err := p.do(ctx, act, i == lastFocus); err != nil {
			p.fail(act, err)
		}
	}
	return p.ids, errors.Join(p.errs...)
}

// create runs CreateTab/SplitPane with the session's saved profile, falling back to the default
// profile if that profile no longer exists.
func (p *applier) create(ctx context.Context, sessRef string, fn func(profile string) error) error {
	prof := p.profile[sessRef]
	err := fn(prof)
	if err != nil && prof != "" && strings.Contains(err.Error(), "INVALID_PROFILE_NAME") {
		p.a.log.Warn("iterm2: profile missing, using default", "profile", prof)
		err = fn("")
	}
	return err
}

func (p *applier) do(ctx context.Context, act restore.TerminalAction, finalFocus bool) error {
	c := p.c
	switch act.Kind {
	case restore.TAKeep:
		ref := firstNonEmpty(act.Ref, act.Session)
		if ref != "" && act.LiveID != "" {
			p.ids[ref] = act.LiveID
		}
		return nil

	case restore.TAWindow:
		err := p.create(ctx, act.Session, func(prof string) error {
			w, t, s, err := c.CreateTab(ctx, "", prof, commandProps(act.Command))
			if err == nil {
				p.ids[act.Ref], p.ids[act.Tab], p.ids[act.Session] = w, t, s
			}
			return err
		})
		if err != nil {
			return err
		}
		var errs []error
		if act.Frame != nil && act.Frame.W > 0 && act.Frame.H > 0 {
			if err := c.SetWindowProperty(ctx, p.ids[act.Ref], "frame", frameJSON(*act.Frame)); err != nil {
				errs = append(errs, err)
			}
		}
		if act.Fullscreen {
			if err := c.SetWindowProperty(ctx, p.ids[act.Ref], "fullscreen", true); err != nil {
				errs = append(errs, err)
			}
		}
		// Minimized windows cannot be restored: the API has no minimise property.
		return errors.Join(errs...)

	case restore.TATab:
		win, err := p.id(act.Window)
		if err != nil {
			return err
		}
		return p.create(ctx, act.Session, func(prof string) error {
			_, t, s, err := c.CreateTab(ctx, win, prof, commandProps(act.Command))
			if err == nil {
				p.ids[act.Ref], p.ids[act.Session] = t, s
			}
			return err
		})

	case restore.TASplit:
		of, err := p.id(act.Of)
		if err != nil {
			return err
		}
		return p.create(ctx, act.Session, func(prof string) error {
			s, err := c.SplitPane(ctx, of, act.Vertical, act.Before, prof, commandProps(act.Command))
			if err == nil {
				p.ids[act.Session] = s
			}
			return err
		})

	case restore.TALayout:
		return p.layout(ctx, act)

	case restore.TASessionProps:
		return p.sessionProps(ctx, act)

	case restore.TATabTitle:
		t, err := p.id(act.Tab)
		if err != nil {
			return err
		}
		_, err = c.InvokeMethod(ctx, t, "iterm2.set_title(title: "+iterm2Encode(act.Title)+")")
		return err

	case restore.TAWindowTitle:
		w, err := p.id(act.Window)
		if err != nil {
			return err
		}
		_, err = c.InvokeMethod(ctx, w, "iterm2.set_title(title: "+iterm2Encode(act.Title)+")")
		return err

	case restore.TAWindowFrame:
		w, err := p.id(firstNonEmpty(act.Window, act.Ref))
		if err != nil {
			return err
		}
		if act.Frame == nil {
			return errors.New("no frame")
		}
		return c.SetWindowProperty(ctx, w, "frame", frameJSON(*act.Frame))

	case restore.TASelectTab:
		t, err := p.id(act.Tab)
		if err != nil {
			return err
		}
		return c.Activate(ctx, &pb.ActivateRequest{Identifier: &pb.ActivateRequest_TabId{TabId: t}, SelectTab: proto.Bool(true)})

	case restore.TAFocus:
		s, err := p.id(act.Session)
		if err != nil {
			return err
		}
		req := &pb.ActivateRequest{Identifier: &pb.ActivateRequest_SessionId{SessionId: s}, SelectSession: proto.Bool(true)}
		if finalFocus {
			req.SelectTab = proto.Bool(true)
			req.OrderWindowFront = proto.Bool(true)
		}
		return c.Activate(ctx, req)
	}
	return fmt.Errorf("unknown terminal action kind %q", act.Kind)
}

func frameJSON(r model.Rect) map[string]any {
	return map[string]any{
		"origin": map[string]float64{"x": r.X, "y": r.Y},
		"size":   map[string]float64{"width": r.W, "height": r.H},
	}
}

func (p *applier) sessionProps(ctx context.Context, act restore.TerminalAction) error {
	s, err := p.id(act.Session)
	if err != nil {
		return err
	}
	pr := act.Props
	if pr == nil {
		return nil
	}
	var errs []error
	if pr.Name != "" {
		if _, err := p.c.InvokeMethod(ctx, s, "iterm2.set_name(name: "+iterm2Encode(pr.Name)+")"); err != nil {
			errs = append(errs, err)
		}
	}
	kv := map[string]any{}
	if pr.Badge != "" {
		kv["Badge Text"] = pr.Badge
	}
	if pr.TabColor != "" {
		if col, err := colorJSON(pr.TabColor); err != nil {
			errs = append(errs, err)
		} else {
			for _, sfx := range []string{"", " (Dark)", " (Light)"} {
				kv["Use Tab Color"+sfx] = true
				kv["Tab Color"+sfx] = col
			}
		}
	}
	if pr.FontSize > 0 {
		cur, err := p.c.GetProfileProperties(ctx, s, "Normal Font")
		var font string
		if err == nil {
			err = json.Unmarshal(cur["Normal Font"], &font)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("read font: %w", err))
		} else if i := strings.LastIndexByte(font, ' '); i > 0 {
			want := font[:i] + " " + strconv.FormatFloat(pr.FontSize, 'f', -1, 64)
			if want != font {
				kv["Normal Font"] = want
			}
		}
	}
	if len(kv) > 0 {
		if err := p.c.SetProfileProperties(ctx, s, kv); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// layout sets split sizes. SetTabLayout needs the live tree verbatim, so the live tree is fetched
// and each live leaf gets the grid size of the saved leaf whose ref maps to it (by position
// when the ids don't match).
func (p *applier) layout(ctx context.Context, act restore.TerminalAction) error {
	tab, err := p.id(act.Tab)
	if err != nil {
		return err
	}
	if act.Root == nil {
		return nil
	}
	ls, err := p.c.ListSessions(ctx)
	if err != nil {
		return err
	}
	var live *pb.SplitTreeNode
	for _, w := range ls.GetWindows() {
		for _, t := range w.GetTabs() {
			if t.GetTabId() == tab {
				live = t.GetRoot()
			}
		}
	}
	if live == nil {
		return fmt.Errorf("tab %s not found", tab)
	}
	saved := act.Root.Leaves()
	byLive := map[string]*model.TermSession{}
	for _, s := range saved {
		if id, ok := p.ids[s.ID]; ok {
			byLive[id] = s
		}
	}
	root := proto.Clone(live).(*pb.SplitTreeNode)
	var liveLeaves []*pb.SessionSummary
	var walk func(n *pb.SplitTreeNode)
	walk = func(n *pb.SplitTreeNode) {
		for _, l := range n.GetLinks() {
			if s := l.GetSession(); s != nil {
				liveLeaves = append(liveLeaves, s)
			} else {
				walk(l.GetNode())
			}
		}
	}
	walk(root)
	for i, s := range liveLeaves {
		sv := byLive[s.GetUniqueIdentifier()]
		if sv == nil && len(liveLeaves) == len(saved) {
			sv = saved[i]
		}
		if sv == nil || sv.Cols <= 0 || sv.Rows <= 0 {
			continue
		}
		s.GridSize = &pb.Size{Width: proto.Int32(int32(sv.Cols)), Height: proto.Int32(int32(sv.Rows))}
	}
	return p.c.SetTabLayout(ctx, tab, root)
}

// ---------------------------------------------------------------- Subscribe

// Subscribe implements ports.Terminal. It returns when ctx is done or the connection drops;
// reconnecting is the caller's job.
func (a *Adapter) Subscribe(ctx context.Context, fn func(ports.Event)) error {
	c, err := a.Conn(ctx)
	if err != nil {
		return err
	}
	events := make(chan ports.Event, 512)
	push := func(e ports.Event) {
		select {
		case events <- e:
		default: // the consumer is far behind; events are only hints to re-snapshot
		}
	}
	unsub := c.Subscribe(func(n *pb.Notification) {
		if e, ok := toEvent(n); ok {
			push(e)
		}
	})
	defer unsub()

	var reqs []*pb.NotificationRequest
	for _, r := range subscriptionRequests() {
		if err := c.Notify(ctx, r); err != nil {
			if r.GetVariableMonitorRequest() == nil {
				return fmt.Errorf("iterm2: subscribe: %w", err)
			}
			a.log.Warn("iterm2: variable monitor unavailable", "name", r.GetVariableMonitorRequest().GetName(), "err", err)
			continue
		}
		reqs = append(reqs, r)
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), DefaultTimeout)
		defer cancel()
		if c.Err() != nil {
			return
		}
		for _, r := range reqs {
			r = proto.Clone(r).(*pb.NotificationRequest)
			r.Subscribe = proto.Bool(false)
			_ = c.Notify(uctx, r)
		}
	}()
	fn(ports.Event{Kind: "connected"})
	for {
		select {
		case e := <-events:
			fn(e)
		case <-c.Done():
			fn(ports.Event{Kind: "disconnected"})
			return c.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func subscriptionRequests() []*pb.NotificationRequest {
	var out []*pb.NotificationRequest
	for _, t := range []pb.NotificationType{pb.NotificationType_NOTIFY_ON_NEW_SESSION, pb.NotificationType_NOTIFY_ON_TERMINATE_SESSION,
		pb.NotificationType_NOTIFY_ON_LAYOUT_CHANGE, pb.NotificationType_NOTIFY_ON_FOCUS_CHANGE} {
		out = append(out, &pb.NotificationRequest{Subscribe: proto.Bool(true), NotificationType: t.Enum()})
	}
	vars := []struct {
		name  string
		scope pb.VariableScope
	}{
		// Tab-scope monitors reject "all"; the session-scope path works for every tab.
		// Only hand-set titles. Automatic names (e.g. Claude's animated spinner title) and cwd
		// changes are deliberately not monitored: they change constantly, aren't restored, and
		// would wake the daemon many times a minute (cwd comes from the shell hook).
		{"tab.titleOverrideFormat", pb.VariableScope_SESSION},
		{"titleOverrideFormat", pb.VariableScope_WINDOW},
	}
	for _, v := range vars {
		out = append(out, &pb.NotificationRequest{
			Subscribe:        proto.Bool(true),
			NotificationType: pb.NotificationType_NOTIFY_ON_VARIABLE_CHANGE.Enum(),
			Arguments: &pb.NotificationRequest_VariableMonitorRequest{VariableMonitorRequest: &pb.VariableMonitorRequest{
				Name: proto.String(v.name), Scope: v.scope.Enum(), Identifier: proto.String("all")}},
		})
	}
	return out
}

func toEvent(n *pb.Notification) (ports.Event, bool) {
	switch {
	case n.GetNewSessionNotification() != nil:
		return ports.Event{Kind: "session", Session: n.GetNewSessionNotification().GetSessionId()}, true
	case n.GetTerminateSessionNotification() != nil:
		return ports.Event{Kind: "terminated", Session: n.GetTerminateSessionNotification().GetSessionId()}, true
	case n.GetLayoutChangedNotification() != nil:
		return ports.Event{Kind: "layout"}, true
	case n.GetFocusChangedNotification() != nil:
		return ports.Event{Kind: "focus", Session: n.GetFocusChangedNotification().GetSession()}, true
	case n.GetVariableChangedNotification() != nil:
		v := n.GetVariableChangedNotification()
		e := ports.Event{Kind: "title"}
		if v.GetScope() == pb.VariableScope_SESSION {
			e.Session = v.GetIdentifier()
			if v.GetName() == "path" {
				e.Kind = "path"
			}
		}
		return e, true
	}
	return ports.Event{}, false
}

// ---------------------------------------------------------------- ScrollReader

// LineCount implements ports.ScrollReader: "history:overflow:first_visible" from number_of_lines.
func (a *Adapter) LineCount(ctx context.Context, sessionRef string) (string, error) {
	c, err := a.Conn(ctx)
	if err != nil {
		return "", err
	}
	js, err := c.GetProperty(ctx, "", sessionRef, "number_of_lines")
	if err != nil {
		return "", err
	}
	var n struct {
		Overflow     int64 `json:"overflow"`
		Grid         int64 `json:"grid"`
		History      int64 `json:"history"`
		FirstVisible int64 `json:"first_visible"`
	}
	if err := json.Unmarshal([]byte(js), &n); err != nil {
		return "", fmt.Errorf("iterm2: number_of_lines %q: %w", js, err)
	}
	return fmt.Sprintf("%d:%d:%d", n.History, n.Overflow, n.FirstVisible), nil
}

// Lines implements ports.ScrollReader: up to n most recent lines, soft-wrapped rows joined.
func (a *Adapter) Lines(ctx context.Context, sessionRef string, n int) (string, error) {
	if n <= 0 {
		return "", nil
	}
	c, err := a.Conn(ctx)
	if err != nil {
		return "", err
	}
	if n > math.MaxInt32 {
		n = math.MaxInt32
	}
	r, err := c.GetBuffer(ctx, sessionRef, int32(n))
	if err != nil {
		return "", err
	}
	return joinLines(r.GetContents(), n), nil
}

func joinLines(rows []*pb.LineContents, n int) string {
	var lines []string
	var cur strings.Builder
	open := false
	for _, r := range rows {
		cur.WriteString(r.GetText())
		open = true
		if r.GetContinuation() != pb.LineContents_CONTINUATION_SOFT_EOL {
			lines = append(lines, cur.String())
			cur.Reset()
			open = false
		}
	}
	if open {
		lines = append(lines, cur.String())
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}
