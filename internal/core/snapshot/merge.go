// Package snapshot assembles snapshots: merging pane/shell/process information into the
// terminal and tmux structure (§7.4), and the dirty-section debounce logic (§7.3).
package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/resume"
)

// Inputs is everything the merge needs; the caller gathers it (one process-table call,
// pane/shell files, tmux and terminal snapshots).
type Inputs struct {
	ID              string
	BootID          string
	Now             time.Time
	Host            string
	Terminal        *model.TerminalState
	TerminalRunning bool
	Mux             []model.MuxState
	PaneFiles       map[string]model.PaneRecord
	ShellFiles      map[string]model.ShellState
	Procs           []model.ProcEntry
	// Lazy per-process lookups (only called for foreground jobs and claude processes).
	Argv     func(pid int) []string
	Cwd      func(pid int) string
	Children func(pid int) []model.Process
	// Canon canonicalises socket paths (/tmp → /private/tmp on macOS).
	Canon func(string) string
	// ClaudeSession looks up a running claude that has no pane file (started before install,
	// or before the hooks were added) in Claude Code's own registry: session and activity state.
	ClaudeSession func(pid int, started time.Time, argv []string) (*model.ClaudeSession, string)
}

type index struct {
	byPID      map[int]model.ProcEntry
	ttyFG      map[string]int // tty → foreground pgid
	shellByPID map[int]string
	shellByTTY map[string]string
	in         *Inputs
}

// Merge builds a snapshot from inputs. It never fails: anything it can't attribute is left out.
func Merge(in Inputs) *model.Snapshot {
	s := &model.Snapshot{SchemaVersion: model.SchemaVersion, ID: in.ID, BootID: in.BootID, CreatedAt: in.Now,
		TerminalRunning: in.TerminalRunning, Host: in.Host, Panes: map[string]model.PaneRecord{},
		Shells: map[string]model.ShellState{}, Programs: map[string]model.PaneProgram{}}
	if in.Canon == nil {
		in.Canon = func(s string) string { return s }
	}
	if in.PaneFiles == nil {
		in.PaneFiles = map[string]model.PaneRecord{}
	}
	ix := &index{byPID: map[int]model.ProcEntry{}, ttyFG: map[string]int{}, shellByPID: map[int]string{},
		shellByTTY: map[string]string{}, in: &in}
	for _, p := range in.Procs {
		ix.byPID[p.PID] = p
		if p.TTY != "" && p.TPGID > 0 {
			ix.ttyFG[p.TTY] = p.TPGID
		}
	}
	// Live shells, oldest first so the outermost shell on a tty wins.
	type sh struct {
		uuid string
		st   model.ShellState
		at   time.Time
	}
	var shells []sh
	for u, st := range in.ShellFiles {
		p, ok := ix.byPID[st.PID]
		if !ok || st.Closed || !isShellComm(p.Comm) {
			continue
		}
		st.PaneUUID = u
		shells = append(shells, sh{u, st, p.StartedAt})
	}
	sort.Slice(shells, func(i, j int) bool { return shells[i].at.Before(shells[j].at) })
	for _, x := range shells {
		ix.shellByPID[x.st.PID] = x.uuid
		tty := x.st.TTY
		if tty == "" {
			tty = ix.byPID[x.st.PID].TTY
		}
		if _, ok := ix.shellByTTY[tty]; !ok && tty != "" {
			ix.shellByTTY[tty] = x.uuid
		}
	}
	used := map[string]bool{}
	paneCwd := map[string]string{} // pane's own cwd, for panes without shell integration
	// tmux
	clientOf := map[string]model.MuxClient{} // tty → client
	clientSock := map[string]string{}
	for mi := range in.Mux {
		m := in.Mux[mi]
		m.Socket = in.Canon(m.Socket)
		for si := range m.Sessions {
			for wi := range m.Sessions[si].Windows {
				w := &m.Sessions[si].Windows[wi]
				for pi := range w.Panes {
					p := &w.Panes[pi]
					u := ix.uuidFor(p.PID, p.TTY, func(r model.PaneRecord) bool {
						return in.Canon(r.Location.TmuxSocket) == m.Socket && r.Location.TmuxPane == p.ID
					})
					if u == "" {
						// no shell integration in this pane (started before install): a stable
						// identity from its location, so its folder and program are still saved.
						u = locationID("tmux|" + m.Socket + "|" + p.ID)
					}
					p.PaneUUID = u
					used[u] = true
					paneCwd[u] = p.Cwd
					ix.program(s, u, p.TTY, model.PaneLocation{TmuxSocket: m.Socket, TmuxPane: p.ID, TTY: p.TTY})
				}
			}
		}
		for _, c := range m.Clients {
			clientOf[c.TTY] = c
			clientSock[c.TTY] = m.Socket
		}
		s.Mux = append(s.Mux, m)
	}
	// terminal
	if in.Terminal != nil {
		t := *in.Terminal
		t.Windows = append([]model.Window(nil), in.Terminal.Windows...)
		for wi := range t.Windows {
			w := &t.Windows[wi]
			w.Tabs = append([]model.Tab(nil), w.Tabs...)
			for ti := range w.Tabs {
				w.Tabs[ti].Root = cloneTree(w.Tabs[ti].Root)
				for _, l := range w.Tabs[ti].Root.Leaves() {
					u := l.PaneUUID
					if u == "" {
						u = ix.uuidFor(0, l.TTY, func(r model.PaneRecord) bool {
							return r.Location.ITermSession != "" && strings.HasSuffix(r.Location.ITermSession, l.ID) ||
								r.Location.TTY != "" && r.Location.TTY == l.TTY
						})
						if u == "" {
							for uu, st := range in.ShellFiles {
								if st.ITermID != "" && strings.HasSuffix(st.ITermID, ":"+l.ID) && !st.Closed {
									u = uu
								}
							}
						}
					}
					if c, ok := clientOf[l.TTY]; ok && l.TTY != "" {
						l.TmuxSocket, l.TmuxSession, l.TmuxCC = clientSock[l.TTY], c.Session, c.ControlMode
					}
					if u == "" && l.ID != "" {
						u = locationID("term|" + t.App + "|" + l.ID)
					}
					if u == "" {
						continue
					}
					l.PaneUUID = u
					used[u] = true
					paneCwd[u] = l.Cwd
					if l.TmuxSession == "" {
						ix.program(s, u, l.TTY, model.PaneLocation{ITermSession: l.ID, TTY: l.TTY})
					} else {
						s.Programs[u] = model.PaneProgram{Kind: model.KindShell}
					}
				}
			}
		}
		s.Terminal = &t
	}
	for u := range used {
		if r, ok := in.PaneFiles[u]; ok {
			if k := s.Programs[u].Kind; r.Claude != nil && k != model.KindClaude && k != model.KindHeadless {
				// The pane's claude has exited, or runs somewhere else (the record came with an
				// inherited identity, e.g. a tab that started a tmux server): keep the record
				// (history) but it isn't this pane's session and won't be resumed here.
				r.Claude = nil
				r.Activity = nil
			}
			s.Panes[u] = r
		}
		if st, ok := in.ShellFiles[u]; ok {
			st.PaneUUID = u
			s.Shells[u] = st
		} else if c := paneCwd[u]; c != "" {
			// no shell file: still reopen the pane in its folder.
			s.Shells[u] = model.ShellState{PaneUUID: u, Cwd: c}
		}
	}
	return s
}

// locationID is a stable pane identity derived from where a pane lives, for panes whose
// shell never reported one (same shape as the hook's location ids).
func locationID(loc string) string {
	h := sha256.Sum256([]byte(loc))
	x := hex.EncodeToString(h[:16])
	return "loc-" + x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}

func isShellComm(c string) bool {
	c = strings.TrimPrefix(path.Base(c), "-")
	switch c {
	case "zsh", "bash", "sh", "fish", "dash", "ksh":
		return true
	}
	return false
}

func (ix *index) claudeAlive(r model.PaneRecord) bool {
	if r.Claude == nil || r.Claude.PID == 0 {
		return false
	}
	p, ok := ix.byPID[r.Claude.PID]
	if !ok {
		return false
	}
	// Guard against pid reuse: the process must have started before the session was recorded.
	return !p.StartedAt.After(r.Claude.StartedAt.Add(time.Minute))
}

// uuidFor finds the pane identity for a pane whose shell pid / tty is known.
func (ix *index) uuidFor(pid int, tty string, match func(model.PaneRecord) bool) string {
	if u, ok := ix.shellByPID[pid]; ok && pid != 0 {
		return u
	}
	if u, ok := ix.shellByTTY[tty]; ok && tty != "" {
		return u
	}
	// pane started before Lazarus: a pane file with a live claude in this location
	var best string
	var bestAt time.Time
	for u, r := range ix.in.PaneFiles {
		if match(r) && ix.claudeAlive(r) && r.UpdatedAt.After(bestAt) {
			best, bestAt = u, r.UpdatedAt
		}
	}
	return best
}

// program records what runs in the foreground of tty for pane u (§7.4).
func (ix *index) program(s *model.Snapshot, u, tty string, loc model.PaneLocation) {
	if r, ok := ix.in.PaneFiles[u]; ok && ix.claudeAlive(r) {
		cp := ix.byPID[r.Claude.PID]
		if tty == "" || cp.TTY == "" || cp.TTY == tty {
			if r.Claude.Headless {
				s.Programs[u] = model.PaneProgram{Kind: model.KindHeadless, Job: ix.job(cp.PGID, tty)}
			} else {
				s.Programs[u] = model.PaneProgram{Kind: model.KindClaude}
			}
			r.Claude.Children = ix.backgroundShells(r.Claude.PID)
			ix.in.PaneFiles[u] = r
			return
		}
	}
	fg, ok := ix.ttyFG[tty]
	if !ok || tty == "" {
		s.Programs[u] = model.PaneProgram{Kind: model.KindShell}
		return
	}
	if _, isShell := ix.shellByPID[fg]; isShell {
		s.Programs[u] = model.PaneProgram{Kind: model.KindShell}
		return
	}
	if p, ok := ix.byPID[fg]; ok && isShellComm(p.Comm) && !ix.isScript(fg) {
		s.Programs[u] = model.PaneProgram{Kind: model.KindShell}
		return
	}
	job := ix.job(fg, tty)
	if len(job) == 0 {
		s.Programs[u] = model.PaneProgram{Kind: model.KindShell}
		return
	}
	// claude without a pane record (started before install), possibly under a wrapper such as
	// `zsh -c "claude …; exec zsh"`: find its session in Claude Code's registry.
	for _, jp := range job {
		if resume.Kind(jp.Argv) != model.KindClaude {
			continue
		}
		if r, ok := ix.registryClaude(u, jp, loc); ok {
			ix.in.PaneFiles[u] = r
			s.Programs[u] = model.PaneProgram{Kind: model.KindClaude}
			return
		}
	}
	kind := resume.Kind(job[0].Argv)
	if kind == model.KindClaude {
		kind = model.KindProgram // not resumable without a session id
	}
	s.Programs[u] = model.PaneProgram{Kind: kind, Job: job}
}

// registryClaude builds a pane record for a claude process Lazarus has no pane file for.
func (ix *index) registryClaude(u string, p model.Process, loc model.PaneLocation) (model.PaneRecord, bool) {
	if ix.in.ClaudeSession == nil {
		return model.PaneRecord{}, false
	}
	started := ix.byPID[p.PID].StartedAt
	c, state := ix.in.ClaudeSession(p.PID, started, p.Argv)
	if c == nil || c.Headless {
		return model.PaneRecord{}, false
	}
	c.PID, c.StartedAt = p.PID, started
	c.Children = ix.backgroundShells(p.PID)
	r := model.PaneRecord{SchemaVersion: model.SchemaVersion, PaneUUID: u, Location: loc, Claude: c, UpdatedAt: ix.in.Now}
	if state != "" {
		r.Activity = &model.Activity{State: state, UpdatedAt: ix.in.Now}
	}
	return r, true
}

// isScript reports whether a shell process runs a script or -c command (a program) rather than
// being an interactive shell.
func (ix *index) isScript(pid int) bool {
	if ix.in.Argv == nil {
		return false
	}
	a := ix.in.Argv(pid)
	if len(a) < 2 {
		return false
	}
	return a[1] == "-c" || !strings.HasPrefix(a[1], "-")
}

// job returns the processes of process group pgid (leader first), with argv and cwd.
func (ix *index) job(pgid int, tty string) []model.Process {
	var ps []model.ProcEntry
	for _, p := range ix.in.Procs {
		if p.PGID == pgid && (tty == "" || p.TTY == tty) {
			ps = append(ps, p)
		}
	}
	sort.Slice(ps, func(i, j int) bool {
		if (ps[i].PID == pgid) != (ps[j].PID == pgid) {
			return ps[i].PID == pgid
		}
		return ps[i].StartedAt.Before(ps[j].StartedAt)
	})
	if len(ps) > 8 {
		ps = ps[:8]
	}
	var out []model.Process
	for _, p := range ps {
		pr := model.Process{PID: p.PID, PPID: p.PPID, PGID: p.PGID, StartedAt: p.StartedAt, Argv: []string{p.Comm}}
		if ix.in.Argv != nil {
			if a := ix.in.Argv(p.PID); len(a) > 0 {
				pr.Argv = resume.MaskArgv(a)
			}
		}
		if ix.in.Cwd != nil {
			pr.Cwd = ix.in.Cwd(p.PID)
		}
		out = append(out, pr)
	}
	return out
}

// backgroundShells finds, in the process table already taken, the shell commands (Bash tool,
// background tasks) started by a claude process and reads argv/cwd only for those few.
func (ix *index) backgroundShells(pid int) []model.Process {
	kids := map[int][]model.ProcEntry{}
	for _, p := range ix.in.Procs {
		kids[p.PPID] = append(kids[p.PPID], p)
	}
	var cands []model.Process
	for _, k := range kids[pid] {
		if !isShellComm(k.Comm) {
			continue // MCP servers, helpers
		}
		pr := model.Process{PID: k.PID, PPID: k.PPID, PGID: k.PGID, StartedAt: k.StartedAt, Argv: []string{k.Comm}}
		if ix.in.Argv != nil {
			if a := ix.in.Argv(k.PID); len(a) > 0 {
				pr.Argv = a
			}
		}
		if ix.in.Cwd != nil {
			pr.Cwd = ix.in.Cwd(k.PID)
		}
		cands = append(cands, pr)
	}
	return backgroundShells(cands)
}

// backgroundShells keeps the shell commands claude started (Bash tool, background tasks),
// not MCP servers or other helpers.
func backgroundShells(ch []model.Process) []model.Process {
	var out []model.Process
	for _, c := range ch {
		c.Argv = resume.MaskArgv(c.Argv)
		if len(c.Argv) >= 2 && isShellComm(c.Argv[0]) {
			for _, a := range c.Argv[1:] {
				if a == "-c" || strings.HasPrefix(a, "-c") || a == "-lc" {
					c.Env = nil
					out = append(out, c)
					break
				}
			}
		}
	}
	return out
}

func cloneTree(n *model.SplitNode) *model.SplitNode {
	if n == nil {
		return nil
	}
	out := &model.SplitNode{Vertical: n.Vertical}
	if n.Session != nil {
		s := *n.Session
		out.Session = &s
	}
	for _, c := range n.Children {
		out.Children = append(out.Children, cloneTree(c))
	}
	return out
}
