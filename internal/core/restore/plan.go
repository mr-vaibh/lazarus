package restore

import (
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/resume"
)

// ShellScripter renders shell-specific restore lines. Implemented by the zsh/bash adapters.
type ShellScripter interface {
	Name() string
	RestoreCommands(s model.ShellState) []string
	// ReadyLine puts cmd on the command line without running it (press Enter to run).
	ReadyLine(cmd string) string
	// Banner prints a highlighted one-line message.
	Banner(msg string) string
}

// World answers questions about the filesystem without the planner touching it.
type World interface {
	DirExists(p string) bool
	FileExists(p string) bool
}

// Live is what is running right now (§10.2).
type Live struct {
	Mux         map[string]*model.MuxState // by socket path
	Terminal    *model.TerminalState
	ClaudeAlive map[string]bool // pane uuid → its claude process is alive
}

// Options configure a plan.
type Options struct {
	Now          time.Time
	CrashTime    time.Time
	Config       policy.Config
	Only         string // "", "tmux", "terminal"
	NoPrograms   bool
	NoContinue   bool
	Bin          string // absolute path of the lazarus binary
	RestoreDir   string // where restore scripts go
	VimDir       string
	Shells       map[string]ShellScripter
	DefaultShell string
	Template     string
	PrevContinue []policy.ContinueRecord
	FileFlags    []string          // possibly damaged files (journal check)
	Locks        []string          // git locks removed
	UnsentInput  map[string]string // pane uuid → text typed but not sent
	Transcripts  map[string]bool   // session id → transcript exists
	HistoryLast  map[string]string // pane uuid → last history line (the command that started the job)
	TerminalName string            // live terminal adapter name ("none" for tmux-only)
	Agent        AgentCommander
}

// AgentCommander builds the claude resume command line (implemented by the claudecode adapter).
type AgentCommander interface {
	ResumeCommand(s model.ClaudeSession, briefing string) []string
}

type planner struct {
	s       *model.Snapshot
	live    Live
	o       Options
	w       World
	p       *Plan
	cls     *resume.Classifier
	claudeN int
	// pane uuid → where its launch lives, to dedupe across tmux and terminal
	launched map[string]bool
}

// Plan builds the restore plan for snapshot s given the live state. It never touches the OS.
func BuildPlan(s *model.Snapshot, live Live, o Options, w World) *Plan {
	if o.DefaultShell == "" {
		o.DefaultShell = "zsh"
	}
	pl := &planner{s: s, live: live, o: o, w: w, p: &Plan{SnapshotID: s.ID, GraceS: o.Config.AutoContinueGraceS},
		cls:      resume.NewClassifier(o.Config.AutoRestart, o.Config.NeverAuto, o.Config.AutoRestartMode),
		launched: map[string]bool{}}
	if o.Config.AutoContinueMaxAgeH > 0 && !o.CrashTime.IsZero() &&
		o.Now.Sub(o.CrashTime) > time.Duration(o.Config.AutoContinueMaxAgeH)*time.Hour {
		pl.p.AskStale = true
	}
	if o.Only != "terminal" {
		muxes := append([]model.MuxState(nil), s.Mux...)
		sort.Slice(muxes, func(i, j int) bool { return muxes[i].Socket < muxes[j].Socket })
		for i := range muxes {
			pl.planMux(&muxes[i])
		}
	}
	if o.Only != "tmux" && s.Terminal != nil {
		pl.planTerminal(s.Terminal)
	}
	pl.manualCommands()
	return pl.p
}

func (pl *planner) warn(f string, a ...any) {
	pl.p.Warnings = append(pl.p.Warnings, fmt.Sprintf(f, a...))
}

// ---- tmux ----

func tgt(sess string) string                 { return sess + ":" }
func wtgt(sess string, idx int) string       { return sess + ":" + strconv.Itoa(idx) }
func ptgt(sess string, idx, pane int) string { return wtgt(sess, idx) + "." + strconv.Itoa(pane) }

func (pl *planner) planMux(m *model.MuxState) {
	liveSrv := pl.live.Mux[m.Socket]
	mp := MuxPlan{Socket: m.Socket, Live: liveSrv != nil}
	add := func(desc string, argv ...string) { mp.Actions = append(mp.Actions, MuxAction{Argv: argv, Desc: desc}) }
	opt := func(desc string, argv ...string) {
		mp.Actions = append(mp.Actions, MuxAction{Argv: argv, Desc: desc, Optional: true})
	}
	liveSess := map[string]*model.MuxSession{}
	if liveSrv != nil {
		for i := range liveSrv.Sessions {
			liveSess[liveSrv.Sessions[i].Name] = &liveSrv.Sessions[i]
		}
	}
	sessions := append([]model.MuxSession(nil), m.Sessions...)
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].Created < sessions[j].Created })

	groupLeader := map[string]string{} // group → first session created in it
	windowHome := map[string]string{}  // window id → "session:index" where it was first created
	created := map[string]bool{}

	for si := range sessions {
		se := &sessions[si]
		ls := liveSess[se.Name]
		if ls != nil {
			pl.p.Summary.Reattached = append(pl.p.Summary.Reattached, "tmux session "+se.Name)
		}
		// Grouped session whose leader we already handled: create as a group member.
		if se.Group != "" {
			if leader, ok := groupLeader[se.Group]; ok {
				if ls == nil {
					add("grouped session "+se.Name, "new-session", "-d", "-s", se.Name, "-t", leader)
					created[se.Name] = true
					pl.p.Summary.TmuxSess++
					pl.sessionTail(&mp, se, add, opt)
				}
				continue
			}
			groupLeader[se.Group] = se.Name
		}
		liveIdx := map[int]bool{}
		if ls != nil {
			for _, w := range ls.Windows {
				liveIdx[w.Index] = true
			}
		}
		wins := append([]model.MuxWindow(nil), se.Windows...)
		sort.Slice(wins, func(i, j int) bool { return wins[i].Index < wins[j].Index })
		first := ls == nil
		for wi := range wins {
			w := &wins[wi]
			if liveIdx[w.Index] {
				continue
			}
			if home, ok := windowHome[w.ID]; ok && w.Linked {
				add("link window "+w.ID, "link-window", "-d", "-s", home, "-t", wtgt(se.Name, w.Index))
				continue
			}
			pl.planWindow(&mp, se, w, first, add, opt)
			first = false
			windowHome[w.ID] = se.Name + ":" + strconv.Itoa(w.Index)
		}
		if ls == nil {
			created[se.Name] = true
			pl.p.Summary.TmuxSess++
			pl.sessionTail(&mp, se, add, opt)
		}
	}
	// Buffers: oldest first so the newest ends on top. Skip names that exist live.
	liveBuf := map[string]bool{}
	if liveSrv != nil {
		for _, b := range liveSrv.Buffers {
			liveBuf[b.Name] = true
		}
	}
	for i := len(m.Buffers) - 1; i >= 0; i-- {
		b := m.Buffers[i]
		if liveBuf[b.Name] || resume.LooksSecret(b.Data) {
			continue
		}
		opt("paste buffer "+b.Name, "set-buffer", "-b", b.Name, "--", b.Data)
	}
	if liveSrv == nil {
		keys := sortedKeys(m.ServerOptions)
		for _, k := range keys {
			opt("server option "+k, "set-option", "-s", k, m.ServerOptions[k])
		}
	}
	if len(mp.Actions) > 0 {
		pl.p.Mux = append(pl.p.Mux, mp)
	}
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// planWindow creates one window (and the session, if first) with all its panes.
func (pl *planner) planWindow(mp *MuxPlan, se *model.MuxSession, w *model.MuxWindow, newSession bool,
	add func(string, ...string), opt func(string, ...string)) {
	panes := append([]model.MuxPane(nil), w.Panes...)
	sort.Slice(panes, func(i, j int) bool { return panes[i].Index < panes[j].Index })
	if len(panes) == 0 {
		return
	}
	nameArgs := func() []string {
		if w.AutomaticRename {
			return nil
		}
		return []string{"-n", w.Name}
	}
	p0 := &panes[0]
	u0 := pl.paneUUID(mp.Socket, p0)
	env0 := pl.envArgs(u0)
	cwd0 := pl.cwdFor(u0, p0.Cwd)
	ww, wh := windowSize(w)
	if newSession {
		argv := []string{"new-session", "-d", "-s", se.Name, "-x", strconv.Itoa(ww), "-y", strconv.Itoa(wh), "-c", cwd0}
		argv = append(argv, nameArgs()...)
		argv = append(argv, env0...)
		add("session "+se.Name+" window "+strconv.Itoa(w.Index), argv...)
		// new-session -e also sets the session environment; remove it so later panes don't inherit the identity.
		opt("", "set-environment", "-t", se.Name, "-u", "LAZARUS_PANE_UUID")
		opt("", "set-environment", "-t", se.Name, "-u", "LAZARUS_RESTORE")
		// The first window lands on base-index; move it to its saved index. Optional: tmux
		// refuses ("same index") when base-index already equals the saved index.
		opt("window index "+strconv.Itoa(w.Index), "move-window", "-s", tgt(se.Name), "-t", wtgt(se.Name, w.Index))
	} else {
		argv := []string{"new-window", "-d", "-t", wtgt(se.Name, w.Index), "-c", cwd0}
		argv = append(argv, nameArgs()...)
		argv = append(argv, env0...)
		add("window "+se.Name+":"+strconv.Itoa(w.Index), argv...)
	}
	pl.p.Summary.Panes++
	pl.addLaunch(u0, fmt.Sprintf("tmux %s:%d.%d", se.Name, w.Index, p0.Index), p0.Scroll, p0.InMode, p0.ScrollPos)
	for i := 1; i < len(panes); i++ {
		p := &panes[i]
		u := pl.paneUUID(mp.Socket, p)
		argv := []string{"split-window", "-d", "-t", ptgt(se.Name, w.Index, panes[i-1].Index), "-c", pl.cwdFor(u, p.Cwd)}
		argv = append(argv, pl.envArgs(u)...)
		add(fmt.Sprintf("pane %s:%d.%d", se.Name, w.Index, p.Index), argv...)
		// Re-tile so the next split always has room; the saved layout is applied after.
		opt("", "select-layout", "-t", wtgt(se.Name, w.Index), "tiled")
		pl.p.Summary.Panes++
		pl.addLaunch(u, fmt.Sprintf("tmux %s:%d.%d", se.Name, w.Index, p.Index), p.Scroll, p.InMode, p.ScrollPos)
	}
	if w.Layout != "" {
		opt("layout", "select-layout", "-t", wtgt(se.Name, w.Index), w.Layout)
	}
	if !w.AutomaticRename {
		opt("", "set-option", "-w", "-t", wtgt(se.Name, w.Index), "automatic-rename", "off")
	}
	for _, p := range panes {
		if p.Title != "" && !defaultTitle(p.Title) {
			opt("pane title", "select-pane", "-t", ptgt(se.Name, w.Index, p.Index), "-T", p.Title)
		}
		for _, k := range sortedKeys(p.Options) {
			opt("pane option "+k, "set-option", "-p", "-t", ptgt(se.Name, w.Index, p.Index), k, p.Options[k])
		}
	}
	for _, k := range sortedKeys(w.Options) {
		if k == "automatic-rename" {
			continue
		}
		opt("window option "+k, "set-option", "-w", "-t", wtgt(se.Name, w.Index), k, w.Options[k])
	}
	for _, p := range panes {
		if p.Active {
			opt("active pane", "select-pane", "-t", ptgt(se.Name, w.Index, p.Index))
		}
	}
	if w.Zoomed {
		opt("zoom", "resize-pane", "-Z", "-t", wtgt(se.Name, w.Index))
	}
}

// defaultTitle reports whether a pane title is tmux's default (the host name), which we don't restore.
func defaultTitle(t string) bool {
	return t == "" || !strings.ContainsAny(t, " ") && strings.Contains(t, ".local")
}

func windowSize(w *model.MuxWindow) (int, int) {
	ww, wh := 0, 0
	if lw, lh, ok := layoutSize(w.Layout); ok {
		ww, wh = lw, lh
	}
	if ww <= 0 {
		ww = 200
	}
	if wh <= 0 {
		wh = 50
	}
	return ww, wh
}

// layoutSize parses "csum,WxH,x,y..." from a tmux layout string.
func layoutSize(l string) (int, int, bool) {
	i := strings.IndexByte(l, ',')
	if i < 0 {
		return 0, 0, false
	}
	rest := l[i+1:]
	j := strings.IndexByte(rest, ',')
	if j < 0 {
		return 0, 0, false
	}
	wh := strings.SplitN(rest[:j], "x", 2)
	if len(wh) != 2 {
		return 0, 0, false
	}
	w, e1 := strconv.Atoi(wh[0])
	h, e2 := strconv.Atoi(wh[1])
	return w, h, e1 == nil && e2 == nil
}

// sessionTail restores per-session state after its windows exist.
func (pl *planner) sessionTail(mp *MuxPlan, se *model.MuxSession, add func(string, ...string), opt func(string, ...string)) {
	for _, k := range sortedKeys(se.Options) {
		opt("session option "+k, "set-option", "-t", se.Name, k, se.Options[k])
	}
	for _, k := range sortedKeys(se.Env) {
		if resume.SecretName(k, pl.o.Config.SecretNamePatterns) {
			continue
		}
		opt("session env "+k, "set-environment", "-t", se.Name, k, se.Env[k])
	}
	var active, last *model.MuxWindow
	for i := range se.Windows {
		if se.Windows[i].Active {
			active = &se.Windows[i]
		}
		if se.Windows[i].Last {
			last = &se.Windows[i]
		}
	}
	if last != nil {
		opt("last window", "select-window", "-t", wtgt(se.Name, last.Index))
	}
	if active != nil {
		opt("active window", "select-window", "-t", wtgt(se.Name, active.Index))
	}
}

func (pl *planner) envArgs(uuid string) []string {
	return []string{"-e", "LAZARUS_PANE_UUID=" + uuid, "-e", "LAZARUS_RESTORE=" + uuid}
}

func (pl *planner) paneUUID(socket string, p *model.MuxPane) string {
	if p.PaneUUID != "" {
		return p.PaneUUID
	}
	return DerivedUUID(pl.s.ID, socket, p.ID)
}

// cwdFor picks the directory a pane starts in: the shell's saved cwd, else the pane's,
// falling back to the nearest existing parent (§10.5).
func (pl *planner) cwdFor(uuid, fallback string) string {
	cwd := fallback
	if sh, ok := pl.s.Shells[uuid]; ok && sh.Cwd != "" {
		cwd = sh.Cwd
	}
	if cwd == "" {
		return "~"
	}
	return pl.existingDir(cwd)
}

func (pl *planner) existingDir(d string) string {
	for p := filepath.Clean(d); ; p = filepath.Dir(p) {
		if pl.w.DirExists(p) {
			return p
		}
		if p == "/" || p == "." {
			return "/"
		}
	}
}

// ---- terminal ----

func (pl *planner) planTerminal(t *model.TerminalState) {
	liveByUUID := map[string]string{} // pane uuid → live session id
	liveWinOf := map[string]string{}  // live session id → live window id
	if lt := pl.live.Terminal; lt != nil {
		for _, w := range lt.Windows {
			for _, tab := range w.Tabs {
				for _, l := range tab.Root.Leaves() {
					if l.PaneUUID != "" {
						liveByUUID[l.PaneUUID] = l.ID
					}
					liveWinOf[l.ID] = w.ID
				}
			}
		}
	}
	sn := 0
	newRef := func(prefix string) string { sn++; return prefix + strconv.Itoa(sn) }
	add := func(a TerminalAction) { pl.p.Terminal = append(pl.p.Terminal, a) }
	var focus string
	for wi, w := range t.Windows {
		// Is any of this window's sessions alive? Then reuse that live window.
		liveWin := ""
		for _, tab := range w.Tabs {
			for _, l := range tab.Root.Leaves() {
				if id, ok := liveByUUID[l.PaneUUID]; ok && l.PaneUUID != "" {
					liveWin = liveWinOf[id]
				}
			}
		}
		wref := newRef("w")
		created := false
		if liveWin != "" {
			add(TerminalAction{Kind: TAKeep, Ref: wref, LiveID: liveWin, Desc: "window " + strconv.Itoa(wi+1) + " still open"})
			created = true
		}
		var selectedRef string
		for ti, tab := range w.Tabs {
			if tab.TmuxCC {
				continue // iTerm2 recreates tmux integration windows when the gateway re-attaches with -CC
			}
			leaves := tab.Root.Leaves()
			if len(leaves) == 0 {
				pl.warn("window %d tab %d: no sessions saved; skipped", wi+1, ti+1)
				continue
			}
			alive := false
			for _, l := range leaves {
				if _, ok := liveByUUID[l.PaneUUID]; ok && l.PaneUUID != "" {
					alive = true
				}
			}
			if alive {
				for _, l := range leaves {
					if id, ok := liveByUUID[l.PaneUUID]; ok {
						add(TerminalAction{Kind: TAKeep, Session: l.PaneUUID, LiveID: id, Desc: "tab still open"})
					}
				}
				continue
			}
			tref := newRef("t")
			refs := map[*model.TermSession]string{}
			for _, l := range leaves {
				refs[l] = newRef("s")
			}
			first := leaves[0]
			cmd := pl.sessionCommand(first)
			if !created {
				fr := w.Frame
				add(TerminalAction{Kind: TAWindow, Ref: wref, Tab: tref, Session: refs[first], Command: cmd, Frame: &fr,
					Fullscreen: w.Fullscreen, Minimized: w.Minimized})
				created = true
				pl.p.Summary.Windows++
			} else {
				add(TerminalAction{Kind: TATab, Ref: tref, Window: wref, Session: refs[first], Command: cmd})
			}
			pl.p.Summary.Tabs++
			pl.planSplits(tab.Root, refs, add)
			if len(leaves) > 1 {
				add(TerminalAction{Kind: TALayout, Tab: tref, Root: refTree(tab.Root, refs)})
			}
			for _, l := range leaves {
				if l.NameOverride != "" || l.Badge != "" || l.TabColor != "" || l.FontSize > 0 || l.Profile != "" {
					add(TerminalAction{Kind: TASessionProps, Session: refs[l], Props: &SessionProps{Name: l.NameOverride,
						Badge: l.Badge, TabColor: l.TabColor, Profile: l.Profile, FontSize: l.FontSize}})
				}
			}
			if tab.TitleOverride != "" {
				add(TerminalAction{Kind: TATabTitle, Tab: tref, Title: tab.TitleOverride})
			}
			if ti == w.SelectedTab {
				selectedRef = tref
			}
			for _, l := range leaves {
				if l.ID == tab.ActiveSession {
					add(TerminalAction{Kind: TAFocus, Session: refs[l]})
					if w.ID == t.FocusedWindow {
						focus = refs[l]
					}
				}
			}
		}
		if created && liveWin == "" {
			if w.TitleOverride != "" {
				add(TerminalAction{Kind: TAWindowTitle, Window: wref, Title: w.TitleOverride})
			}
			if selectedRef != "" {
				add(TerminalAction{Kind: TASelectTab, Tab: selectedRef})
			}
		}
	}
	if focus != "" {
		add(TerminalAction{Kind: TAFocus, Session: focus})
	}
}

// planSplits replays a split tree: each container's first child keeps the region's session,
// the others are split off in order.
func (pl *planner) planSplits(n *model.SplitNode, refs map[*model.TermSession]string, add func(TerminalAction)) {
	if n == nil || n.Session != nil || len(n.Children) == 0 {
		return
	}
	firstLeaf := func(c *model.SplitNode) *model.TermSession {
		l := c.Leaves()
		if len(l) == 0 {
			return nil
		}
		return l[0]
	}
	prev := firstLeaf(n.Children[0])
	for _, c := range n.Children[1:] {
		fl := firstLeaf(c)
		if fl == nil || prev == nil {
			continue
		}
		add(TerminalAction{Kind: TASplit, Of: refs[prev], Session: refs[fl], Vertical: n.Vertical, Command: pl.sessionCommand(fl)})
		prev = fl
	}
	for _, c := range n.Children {
		pl.planSplits(c, refs, add)
	}
}

func refTree(n *model.SplitNode, refs map[*model.TermSession]string) *model.SplitNode {
	if n == nil {
		return nil
	}
	if n.Session != nil {
		s := *n.Session
		s.ID = refs[n.Session]
		s.Scroll = nil
		return &model.SplitNode{Session: &s}
	}
	out := &model.SplitNode{Vertical: n.Vertical}
	for _, c := range n.Children {
		out.Children = append(out.Children, refTree(c, refs))
	}
	return out
}

// sessionCommand is what a restored terminal session runs: lazarus pane-exec <uuid>, which
// starts the login shell with the pane's identity; the shell then sources the restore script.
func (pl *planner) sessionCommand(l *model.TermSession) []string {
	u := l.PaneUUID
	if u == "" {
		u = DerivedUUID(pl.s.ID, "term", l.ID)
		l.PaneUUID = u
	}
	pl.p.Summary.Panes++
	pl.addTermLaunch(u, l)
	return []string{pl.o.Bin, "pane-exec", u}
}

func (pl *planner) addTermLaunch(u string, l *model.TermSession) {
	where := "terminal session " + l.ID
	if l.TmuxSession != "" {
		pl.addLaunchAttach(u, where, l)
		return
	}
	pl.addLaunch(u, where, l.Scroll, false, 0)
}

// ---- per-pane scripts ----

func (pl *planner) shellFor(u string) (ShellScripter, model.ShellState, bool) {
	st, ok := pl.s.Shells[u]
	name := st.Shell
	if name == "" {
		name = pl.o.DefaultShell
	}
	sh := pl.o.Shells[name]
	if sh == nil {
		sh = pl.o.Shells[pl.o.DefaultShell]
	}
	return sh, st, ok
}

func (pl *planner) scriptHead(u string, scroll *model.Scroll, sh ShellScripter, st model.ShellState, hasShell bool) []string {
	var lines []string
	if scroll != nil && len(scroll.Chunks) > 0 {
		lines = append(lines, "command cat -- "+Quote(filepath.Join(pl.o.RestoreDir, u+".scroll")))
	}
	if hasShell {
		if st.Cwd != "" {
			d := pl.existingDir(st.Cwd)
			if d != filepath.Clean(st.Cwd) && sh != nil {
				lines = append(lines, sh.Banner("Lazarus: "+st.Cwd+" no longer exists; opened "+d+" instead"))
				pl.warn("pane %s: missing directory %s, using %s", short(u), st.Cwd, d)
			}
			st.Cwd = d
		}
		if sh != nil {
			lines = append(lines, sh.RestoreCommands(st)...)
		}
	}
	return lines
}

func (pl *planner) addLaunchAttach(u, where string, l *model.TermSession) {
	if pl.launched[u] {
		return
	}
	pl.launched[u] = true
	sh, st, has := pl.shellFor(u)
	lines := pl.scriptHead(u, nil, sh, st, has)
	argv := []string{"tmux", "-S", l.TmuxSocket}
	if l.TmuxCC {
		argv = append(argv, "-CC")
	}
	argv = append(argv, "attach-session", "-t", l.TmuxSession)
	pl.p.Launches = append(pl.p.Launches, Launch{PaneUUID: u, Where: where, Shell: shName(sh), Kind: model.KindProgram,
		Class: model.ClassAutoRestart, Script: lines, Prompt: []string{QuoteArgs(argv)}, Program: QuoteArgs(argv),
		Scroll: nil})
}

func shName(sh ShellScripter) string {
	if sh == nil {
		return ""
	}
	return sh.Name()
}

func short(u string) string {
	if len(u) > 8 {
		return u[:8]
	}
	return u
}

func (pl *planner) addLaunch(u, where string, scroll *model.Scroll, inMode bool, scrollPos int) {
	if pl.launched[u] {
		return
	}
	pl.launched[u] = true
	sh, st, has := pl.shellFor(u)
	l := Launch{PaneUUID: u, Where: where, Shell: shName(sh), Kind: model.KindShell, Scroll: scroll}
	l.Script = pl.scriptHead(u, scroll, sh, st, has)
	if inMode && scrollPos > 0 {
		l.Prompt = append(l.Prompt, "[ -n \"$TMUX_PANE\" ] && tmux copy-mode -t \"$TMUX_PANE\" \\; send-keys -X -t \"$TMUX_PANE\" goto-line "+strconv.Itoa(scrollPos)+" 2>/dev/null")
	}
	if !pl.o.NoPrograms {
		l.Prompt = append(l.Prompt, pl.programLines(u, &l, sh)...)
	}
	pl.p.Launches = append(pl.p.Launches, l)
}

func (pl *planner) programLines(u string, l *Launch, sh ShellScripter) []string {
	banner := func(s string) string {
		if sh == nil {
			return "printf '%s\\n' " + Quote(s)
		}
		return sh.Banner(s)
	}
	ready := func(c string) string {
		if sh == nil {
			return ""
		}
		return sh.ReadyLine(c)
	}
	rec, hasRec := pl.s.Panes[u]
	prog, hasProg := pl.s.Programs[u]
	if hasRec && rec.Claude != nil && (!hasProg || prog.Kind == model.KindClaude || prog.Kind == model.KindHeadless) &&
		rec.ClosedAt == nil && (rec.Activity == nil || rec.Activity.State != model.StateEnded || prog.Kind == model.KindClaude) {
		if pl.live.ClaudeAlive[u] {
			pl.p.Summary.Reattached = append(pl.p.Summary.Reattached, "claude "+short(rec.Claude.SessionID))
			return nil
		}
		return pl.claudeLines(u, l, rec, banner)
	}
	if !hasProg || prog.Kind == model.KindShell || len(prog.Job) == 0 {
		return nil
	}
	cmd := pl.o.HistoryLast[u]
	argv := prog.Job[0].Argv
	if cmd == "" || !historyMatches(cmd, argv) {
		cmd = QuoteArgs(argv)
	}
	l.Program = cmd
	switch prog.Kind {
	case model.KindEditor:
		sess := filepath.Join(pl.o.VimDir, u+".vim")
		l.Kind = model.KindEditor
		if pl.o.Config.EditorRestore && pl.w.FileExists(sess) {
			cmd = Quote(path.Base(argv[0])) + " -S " + Quote(sess)
		}
		pl.p.Summary.Restarted = append(pl.p.Summary.Restarted, cmd)
		return []string{cmd}
	case model.KindHeadless:
		if rec.Claude != nil {
			return pl.claudeLines(u, l, rec, banner)
		}
	}
	class := prog.Class
	if class == "" {
		class = pl.cls.Classify(cmd)
	}
	l.Kind, l.Class = model.KindProgram, class
	switch class {
	case model.ClassAutoRestart:
		pl.p.Summary.Restarted = append(pl.p.Summary.Restarted, cmd)
		alt := ready(cmd)
		if alt == "" {
			alt = ":" // an empty else branch is a shell syntax error
		}
		return []string{
			"if " + Quote(pl.o.Bin) + " gate " + Quote(u) + "; then",
			"  " + cmd,
			"else",
			"  " + alt,
			"fi",
		}
	case model.ClassNeverAuto:
		pl.p.Summary.NeverAuto = append(pl.p.Summary.NeverAuto, cmd)
		return []string{banner("Lazarus: `" + cmd + "` was running when power died — check before re-running (not re-run).")}
	default:
		pl.p.Summary.Ready = append(pl.p.Summary.Ready, cmd)
		return []string{banner("Lazarus: `" + cmd + "` was cut off mid-run — press Enter to run it again."), ready(cmd)}
	}
}

func historyMatches(cmd string, argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	cmds := resume.SplitSimple(cmd)
	b := path.Base(argv[0])
	for _, c := range cmds {
		if len(c) > 0 && (c[0] == b || strings.Contains(strings.Join(argv, " "), c[0])) {
			return true
		}
	}
	return false
}

func (pl *planner) claudeLines(u string, l *Launch, rec model.PaneRecord, banner func(string) string) []string {
	c := rec.Claude
	l.Kind = model.KindClaude
	if c.Headless {
		l.Kind = model.KindHeadless
	}
	tr := pl.o.Transcripts[c.SessionID]
	sess := *c
	sess.Children = nil
	al := &AgentLaunch{SessionID: c.SessionID, Cwd: pl.existingDir(c.Cwd), Args: c.Args, Headless: c.Headless,
		Transcript: tr, Session: &sess}
	if c.Cwd != "" && al.Cwd != filepath.Clean(c.Cwd) {
		pl.warn("claude %s: directory %s no longer exists; starting in %s", short(c.SessionID), c.Cwd, al.Cwd)
	}
	batch := pl.o.Config.ClaudeLaunchBatch
	if batch <= 0 {
		batch = 4
	}
	al.Batch = pl.claudeN / batch
	al.StartAt = float64(al.Batch) * pl.o.Config.ClaudeLaunchGapS
	pl.claudeN++
	pl.p.Summary.Claude++
	label := short(c.SessionID) + " in " + c.Cwd
	if !tr {
		pl.warn("claude %s: transcript missing; starting a fresh claude in %s", short(c.SessionID), c.Cwd)
	}
	wantContinue := resume.ShouldContinue(rec.Activity) && pl.o.Config.AutoContinue && !pl.o.NoContinue && tr
	if c.Headless && !(rec.Activity != nil && rec.Activity.State != model.StateEnded && rec.Activity.State != model.StateIdle) {
		wantContinue = false
	}
	if wantContinue {
		switch policy.DecideContinue(pl.o.PrevContinue, pl.s.ID, c.SessionID, pl.o.CrashTime, pl.o.Now,
			time.Duration(pl.o.Config.AutoContinueMaxAgeH)*time.Hour) {
		case policy.ContinueAlreadyDone:
			wantContinue = false
		case policy.ContinueLoop:
			wantContinue = false
			pl.warn("claude %s crashed again within 2 minutes of being continued; not continuing again", short(c.SessionID))
		case policy.ContinueAskStale:
			// handled at plan level via AskStale
		}
	}
	if wantContinue {
		al.Continue = true
		al.Waiting = rec.Activity.State == model.StateWaitingForMe
		al.Briefing = resume.Render(pl.o.Template, resume.BriefingInput{CrashTime: pl.o.CrashTime, Now: pl.o.Now,
			Activity: rec.Activity, Background: c.Children, FileFlags: underDir(pl.o.FileFlags, repoRoot(c.Cwd, pl.w)),
			LocksFound: underDir(pl.o.Locks, repoRoot(c.Cwd, pl.w))})
		if al.Waiting {
			pl.p.Summary.NeedsYou = append(pl.p.Summary.NeedsYou, label)
		}
		pl.p.Summary.Continued = append(pl.p.Summary.Continued, label)
	} else if pl.o.Config.RestoreUnsentInput && !c.Headless {
		al.UnsentInput = pl.o.UnsentInput[u]
	}
	if c.Headless && !wantContinue {
		// A finished or idle headless run is not re-run.
		l.Agent = nil
		return []string{banner("Lazarus: headless claude run " + short(c.SessionID) + " was not in progress; not re-run.")}
	}
	l.Agent = al
	return []string{"eval \"$(" + Quote(pl.o.Bin) + " launch-cmd " + Quote(u) + ")\""}
}

// manualCommands lists, per pane, how to bring it back by hand if the terminal API is unavailable (§10.6).
func (pl *planner) manualCommands() {
	for _, l := range pl.p.Launches {
		if l.Agent != nil {
			pl.p.Commands = append(pl.p.Commands, fmt.Sprintf("cd %s && %s", Quote(l.Agent.Cwd),
				QuoteArgs(ResumeArgv(pl.o.Agent, l.Agent, ""))))
		}
	}
	for _, m := range pl.s.Mux {
		for _, se := range m.Sessions {
			pl.p.Commands = append(pl.p.Commands, QuoteArgs([]string{"tmux", "-S", m.Socket, "attach", "-t", se.Name}))
		}
	}
}

// ResumeArgv builds the claude command line: claude --resume <id> <saved flags> [-- prompt].
// It never uses --continue. Without a transcript it starts plain claude with the same flags.
func ResumeArgv(ag AgentCommander, a *AgentLaunch, prompt string) []string {
	sess := model.ClaudeSession{SessionID: a.SessionID, Args: a.Args}
	if a.Session != nil {
		sess = *a.Session
	}
	if a.Transcript && ag != nil {
		return ag.ResumeCommand(sess, prompt)
	}
	argv := append([]string{"claude"}, tail(sess.Args)...)
	if a.Transcript {
		argv = append([]string{"claude", "--resume", a.SessionID}, tail(sess.Args)...)
	}
	if prompt != "" {
		argv = append(argv, "--", prompt)
	}
	return argv
}

func tail(a []string) []string {
	if len(a) == 0 {
		return nil
	}
	return a[1:]
}

// repoRoot returns the nearest directory at or above d that contains .git, else d.
func repoRoot(d string, w World) string {
	for p := filepath.Clean(d); p != "/" && p != "."; p = filepath.Dir(p) {
		if w.DirExists(filepath.Join(p, ".git")) || w.FileExists(filepath.Join(p, ".git")) {
			return p
		}
	}
	return filepath.Clean(d)
}

// underDir keeps the entries (paths, possibly followed by " (reason)") inside dir (§10.3: each
// agent's briefing lists only its own repo's files and locks).
func underDir(xs []string, dir string) []string {
	var out []string
	for _, x := range xs {
		if x == dir || strings.HasPrefix(x, dir+"/") {
			out = append(out, x)
		}
	}
	return out
}
