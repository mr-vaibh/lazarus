package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// RestoreOpts are the `lazarus restore` flags.
type RestoreOpts struct {
	From       string
	DryRun     bool
	Only       string
	NoPrograms bool
	NoContinue bool
	Term       ports.Terminal // live terminal adapter, nil if unavailable
	Auto       bool           // triggered by the daemon
	SameBoot   bool           // restore the last snapshot of this boot (terminal crashed/quit)
}

// RestoreSession is written to state/restore/session.json: timing for gate/launch-cmd.
type RestoreSession struct {
	SnapshotID string    `json:"snapshot_id"`
	StartedAt  time.Time `json:"started_at"`
	GraceUntil time.Time `json:"grace_until"`
	CrashTime  time.Time `json:"crash_time"`
	NetworkS   int       `json:"network_wait_s"`
}

// ErrNothingToRestore means there is no pending snapshot.
var ErrNothingToRestore = errors.New("nothing to restore: no pending snapshot (use --from <id>)")

// pickSnapshot chooses what to restore (§7.3 pending rule).
func (a *App) pickSnapshot(o RestoreOpts) (*model.Snapshot, []string, error) {
	if o.From != "" {
		s, err := a.Store().Load(o.From)
		return s, nil, err
	}
	_, metas := a.Metas()
	cands := policy.PendingCandidates(metas, a.BootID())
	if len(cands) == 0 && (o.SameBoot || !o.Auto) {
		cands = policy.SameBootCandidates(metas, a.BootID())
	}
	if len(cands) == 0 && !o.Auto {
		// by hand in the same boot: the newest snapshots, whatever they contain
		for i := len(metas) - 1; i >= 0 && len(cands) <= policy.PendingFallbacks; i-- {
			cands = append([]string{metas[i].ID}, cands...)
		}
	}
	if len(cands) == 0 {
		return nil, nil, ErrNothingToRestore
	}
	s, bad := a.Store().LoadNewestValid(cands)
	if s == nil {
		return nil, bad, fmt.Errorf("every candidate snapshot is unreadable: %v", bad)
	}
	return s, bad, nil
}

// overlayLatest replaces the snapshot's pane and shell copies with newer files written
// before the crash (the hooks write them immediately; snapshots batch them).
func (a *App) overlayLatest(s *model.Snapshot, cutoff time.Time) {
	files := a.ReadPaneFiles()
	for u, r := range s.Panes {
		if f, ok := files[u]; ok && f.UpdatedAt.After(r.UpdatedAt) && (cutoff.IsZero() || f.UpdatedAt.Before(cutoff)) {
			if f.Claude != nil && r.Claude != nil && f.Claude.SessionID == r.Claude.SessionID {
				f.Claude.Children = r.Claude.Children
			}
			s.Panes[u] = f
		}
	}
	shells := a.ReadShellFiles()
	for u, st := range s.Shells {
		if f, ok := shells[u]; ok && f.UpdatedAt.After(st.UpdatedAt) && (cutoff.IsZero() || f.UpdatedAt.Before(cutoff)) {
			f.Closed = false
			s.Shells[u] = f
		}
	}
}

// liveState gathers what is running now.
func (a *App) liveState(ctx context.Context, s *model.Snapshot, term ports.Terminal) restore.Live {
	live := restore.Live{Mux: map[string]*model.MuxState{}, ClaudeAlive: map[string]bool{}}
	servers, _ := a.Tmux.Servers(ctx)
	for _, sock := range servers {
		if ms, err := a.Tmux.Snapshot(ctx, sock); err == nil {
			m := ms
			live.Mux[canon(sock)] = &m
		}
	}
	if term != nil && term.Available(ctx) {
		if ts, err := term.Snapshot(ctx); err == nil {
			// fill pane uuids of live sessions from shell files (iTerm session id / tty)
			shells := a.ReadShellFiles()
			for _, w := range ts.Windows {
				for _, t := range w.Tabs {
					for _, l := range t.Root.Leaves() {
						for u, st := range shells {
							if !st.Closed && ((st.ITermID != "" && strings.HasSuffix(st.ITermID, l.ID)) || (st.TTY != "" && st.TTY == l.TTY)) &&
								a.P.Procs.Alive(st.PID) {
								l.PaneUUID = u
							}
						}
					}
				}
			}
			live.Terminal = &ts
		}
	}
	for u, r := range s.Panes {
		if r.Claude == nil || r.Claude.PID == 0 || !a.P.Procs.Alive(r.Claude.PID) {
			continue
		}
		if st, err := a.P.Procs.StartTime(r.Claude.PID); err == nil && !st.After(r.Claude.StartedAt.Add(time.Minute)) {
			live.ClaudeAlive[u] = true
		}
	}
	return live
}

type osWorld struct{}

func (osWorld) DirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
func (osWorld) FileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// continueRecords reads state/continued.json.
func (a *App) continueRecords() []policy.ContinueRecord {
	var out []policy.ContinueRecord
	b, err := os.ReadFile(filepath.Join(a.L.StateDir, "state", "continued.json")) // #nosec G304
	if err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func (a *App) addContinueRecord(r policy.ContinueRecord) error {
	p := filepath.Join(a.L.StateDir, "state", "continued.json")
	lk, err := fs.LockFile(p+".lock", 5*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = lk.Unlock() }()
	recs := a.continueRecords()
	recs = append(recs, r)
	if len(recs) > 500 {
		recs = recs[len(recs)-500:]
	}
	b, _ := json.Marshal(recs)
	return fs.WriteAtomic(p, b)
}

// PlanRestore builds the plan (and the inputs the executor needs).
func (a *App) PlanRestore(ctx context.Context, o RestoreOpts) (*model.Snapshot, *restore.Plan, []string, error) {
	s, bad, err := a.pickSnapshot(o)
	if err != nil {
		return nil, nil, bad, err
	}
	boot, _ := a.P.System.BootTime()
	cutoff := time.Time{}
	if s.BootID != a.BootID() {
		cutoff = boot
	}
	a.overlayLatest(s, cutoff)
	live := a.liveState(ctx, s, o.Term)
	crash := a.crashTime(s, cutoff)
	tmpl, _ := os.ReadFile(a.L.PromptTemplate()) // #nosec G304
	opts := restore.Options{
		Now: a.Now(), CrashTime: crash, Config: a.Cfg, Only: o.Only, NoPrograms: o.NoPrograms, NoContinue: o.NoContinue,
		Bin: a.Bin, RestoreDir: a.L.RestoreDir(), VimDir: a.L.VimDir(), Shells: a.Shells(false),
		DefaultShell: defaultShell(), Template: string(tmpl), PrevContinue: a.continueRecords(),
		UnsentInput: map[string]string{}, Transcripts: map[string]bool{}, HistoryLast: map[string]string{},
		Agent: a.Agent, TerminalName: termName(o.Term),
	}
	if !o.DryRun {
		opts.Locks = a.removeGitLocks(s, boot)
	} else {
		opts.Locks = a.findGitLocks(s, boot)
	}
	opts.FileFlags = a.damagedFiles()
	for u, r := range s.Panes {
		if r.Claude != nil && r.Claude.TranscriptPath != "" {
			if _, err := os.Stat(r.Claude.TranscriptPath); err == nil {
				opts.Transcripts[r.Claude.SessionID] = true
			}
		}
		if r.Claude != nil && r.Claude.TranscriptPath == "" {
			opts.Transcripts[r.Claude.SessionID] = true // can't check; try resume
		}
		opts.HistoryLast[u] = lastLine(a.L.HistoryFile(u))
		if text, ok := a.paneScroll(s, u); ok {
			if in := UnsentInput(text); in != "" {
				opts.UnsentInput[u] = in
			}
		}
	}
	for u := range s.Programs {
		if _, ok := opts.HistoryLast[u]; !ok {
			opts.HistoryLast[u] = lastLine(a.L.HistoryFile(u))
		}
	}
	p := restore.BuildPlan(s, live, opts, osWorld{})
	for _, b := range bad {
		p.Warnings = append(p.Warnings, "snapshot "+b+" was unreadable; used an older one")
	}
	return s, p, bad, nil
}

func termName(t ports.Terminal) string {
	if t == nil {
		return "none"
	}
	return t.Name()
}

func defaultShell() string {
	if strings.HasSuffix(os.Getenv("SHELL"), "bash") {
		return "bash"
	}
	return "zsh"
}

// crashTime estimates when the machine died: the newest state write before the cutoff.
func (a *App) crashTime(s *model.Snapshot, cutoff time.Time) time.Time {
	t := s.CreatedAt
	for _, r := range s.Panes {
		if r.UpdatedAt.After(t) && (cutoff.IsZero() || r.UpdatedAt.Before(cutoff)) {
			t = r.UpdatedAt
		}
	}
	return t
}

func (a *App) paneScroll(s *model.Snapshot, u string) (string, bool) {
	for _, m := range s.Mux {
		for _, se := range m.Sessions {
			for _, w := range se.Windows {
				for _, p := range w.Panes {
					if p.PaneUUID == u && p.Scroll != nil {
						return fs.GetScroll(a.L.ScrollDir(), p.Scroll)
					}
				}
			}
		}
	}
	if s.Terminal != nil {
		for _, w := range s.Terminal.Windows {
			for _, t := range w.Tabs {
				for _, l := range t.Root.Leaves() {
					if l.PaneUUID == u && l.Scroll != nil {
						return fs.GetScroll(a.L.ScrollDir(), l.Scroll)
					}
				}
			}
		}
	}
	return "", false
}

var (
	boxInput  = regexp.MustCompile(`^\s*│\s*[>❯]\s?(.*?)\s*│\s*$`)
	bareInput = regexp.MustCompile(`^\s*[>❯]\s(.*?)\s*$`)
	ruleLine  = regexp.MustCompile(`^\s*[╭╰─━]{8,}`)
)

// UnsentInput reads text typed into Claude's input box but not sent, from the saved screen.
// It is conservative: unless the box is clearly found it returns "" (§10.4: skip if unreliable).
func UnsentInput(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	start := len(lines) - 25
	if start < 0 {
		start = 0
	}
	tail := lines[start:]
	for i := len(tail) - 1; i >= 1; i-- {
		var m []string
		if m = boxInput.FindStringSubmatch(tail[i]); m == nil {
			if !ruleLine.MatchString(tail[i-1]) {
				continue
			}
			m = bareInput.FindStringSubmatch(tail[i])
		}
		if m == nil {
			continue
		}
		if !ruleLine.MatchString(tail[i-1]) {
			continue
		}
		txt := strings.TrimSpace(m[1])
		if txt == "" || strings.HasPrefix(txt, "Try \"") {
			return ""
		}
		return txt
	}
	return ""
}

func lastLine(p string) string {
	f, err := os.Open(p) // #nosec G304
	if err != nil {
		return ""
	}
	defer f.Close()
	st, _ := f.Stat()
	off := int64(0)
	if st != nil && st.Size() > 8192 {
		off = st.Size() - 8192
	}
	_, _ = f.Seek(off, io.SeekStart)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	last := ""
	var cont strings.Builder
	for sc.Scan() {
		ln := sc.Text()
		if strings.HasSuffix(ln, "\\") {
			cont.WriteString(strings.TrimSuffix(ln, "\\") + "\n")
			continue
		}
		cont.WriteString(ln)
		if s := strings.TrimSpace(cont.String()); s != "" {
			last = s
		}
		cont.Reset()
	}
	return last
}

// Restore plans and executes. It holds restore.lock and marks the snapshot restored only at the end.
func (a *App) Restore(ctx context.Context, o RestoreOpts) (*restore.Plan, error) {
	if err := a.L.EnsureDirs(); err != nil {
		return nil, err
	}
	var lk *fs.Lock
	if !o.DryRun {
		var err error
		lk, err = fs.LockFile(a.L.RestoreLock(), 0)
		if err != nil {
			return nil, fmt.Errorf("another restore is running: %w", err)
		}
		defer func() { _ = lk.Unlock() }()
	}
	s, p, _, err := a.PlanRestore(ctx, o)
	if err != nil {
		return nil, err
	}
	if o.DryRun {
		return p, nil
	}
	logf, _ := os.OpenFile(filepath.Join(a.L.RestoreLogDir(), NewSnapshotID(a.Now())+".log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, fs.FilePerm) // #nosec G304
	logw := func(f string, args ...any) {
		if logf != nil {
			fmt.Fprintf(logf, a.Now().Format(time.RFC3339)+" "+f+"\n", args...)
		}
	}
	defer func() {
		if logf != nil {
			_ = logf.Close()
		}
	}()
	logw("restoring snapshot %s (%d launches)", s.ID, len(p.Launches))
	now := a.Now()
	grace := time.Duration(a.Cfg.AutoContinueGraceS) * time.Second
	sess := RestoreSession{SnapshotID: s.ID, StartedAt: now, GraceUntil: now.Add(grace), CrashTime: a.crashTime(s, time.Time{}),
		NetworkS: a.Cfg.NetworkWaitS}
	_ = os.Remove(a.L.HoldFile())
	if p.AskStale && len(p.Summary.Continued) > 0 {
		// Stale crash: don't continue anything automatically; the user can `lazarus run-all`.
		_ = fs.WriteAtomic(a.L.HoldFile(), []byte("stale\n"))
		p.Warnings = append(p.Warnings, fmt.Sprintf("crash is older than %dh: agents were resumed but not continued — tell them to continue if you want", a.Cfg.AutoContinueMaxAgeH))
	}
	sb, _ := json.Marshal(sess)
	if err := fs.WriteAtomic(filepath.Join(a.L.RestoreDir(), "session.json"), sb); err != nil {
		return p, err
	}
	// 1. Per-pane scripts first, so panes created next find them.
	for _, l := range p.Launches {
		if err := a.writeLaunch(l); err != nil {
			p.Warnings = append(p.Warnings, "pane "+l.Where+": "+err.Error())
			logw("write launch %s: %v", l.PaneUUID, err)
		}
	}
	if n := len(p.Summary.Continued) + len(p.Summary.Restarted); n > 0 && grace > 0 && !p.AskStale {
		_ = a.P.Notify.Notify("Lazarus", fmt.Sprintf("Continuing %d agents and restarting %d processes in %ds — `lazarus hold` to cancel",
			len(p.Summary.Continued), len(p.Summary.Restarted), a.Cfg.AutoContinueGraceS))
	}
	// 2. tmux
	for _, mp := range p.Mux {
		if err := a.Tmux.Apply(ctx, mp.Socket, mp.Actions); err != nil {
			p.Warnings = append(p.Warnings, "tmux "+mp.Socket+": "+err.Error())
			logw("tmux %s: %v", mp.Socket, err)
		}
	}
	// 3. terminal
	if len(p.Terminal) > 0 {
		if o.Term != nil && o.Term.Available(ctx) {
			if err := o.Term.Apply(ctx, p.Terminal); err != nil {
				p.Warnings = append(p.Warnings, "terminal: "+err.Error())
				logw("terminal: %v", err)
			}
		} else {
			p.Warnings = append(p.Warnings, "terminal API unavailable: tmux was restored; run these to bring the rest back by hand")
		}
	}
	// 4. mark restored only after everything was applied
	if err := a.Store().MarkRestored(s.ID, a.BootID()); err != nil {
		logw("mark restored: %v", err)
	}
	a.UpdatePendingPointer()
	lr, _ := json.MarshalIndent(p, "", " ")
	_ = fs.WriteAtomic(a.L.LastRestoreFile(), lr)
	for _, w := range p.Warnings {
		logw("warning: %s", w)
	}
	_ = a.P.Notify.Notify("Lazarus restored your terminal", summaryLine(p))
	return p, nil
}

func summaryLine(p *restore.Plan) string {
	s := p.Summary
	parts := []string{fmt.Sprintf("%d panes", s.Panes)}
	if s.Claude > 0 {
		parts = append(parts, fmt.Sprintf("%d Claude sessions", s.Claude))
	}
	if len(s.Continued) > 0 {
		parts = append(parts, fmt.Sprintf("%d continuing", len(s.Continued)))
	}
	if len(s.NeedsYou) > 0 {
		parts = append(parts, fmt.Sprintf("%d need you", len(s.NeedsYou)))
	}
	if len(s.Restarted) > 0 {
		parts = append(parts, fmt.Sprintf("%d restarted", len(s.Restarted)))
	}
	if len(s.Ready) > 0 {
		parts = append(parts, fmt.Sprintf("%d ready to run", len(s.Ready)))
	}
	if len(p.Warnings) > 0 {
		parts = append(parts, fmt.Sprintf("%d warnings (lazarus status)", len(p.Warnings)))
	}
	return strings.Join(parts, ", ")
}

// writeLaunch writes <uuid>.sh, <uuid>.prompt.sh, <uuid>.scroll and <uuid>.launch.json.
func (a *App) writeLaunch(l restore.Launch) error {
	dir := a.L.RestoreDir()
	if l.Scroll != nil {
		text, _ := fs.GetScroll(a.L.ScrollDir(), l.Scroll)
		if err := fs.WriteAtomic(filepath.Join(dir, l.PaneUUID+".scroll"), []byte(text)); err != nil {
			return err
		}
	}
	script := "# Lazarus restore script (sourced once, then deleted)\n" + strings.Join(l.Script, "\n") + "\n"
	if l.Scroll != nil {
		script += "command rm -f -- " + restore.Quote(filepath.Join(dir, l.PaneUUID+".scroll")) + "\n"
	}
	if err := fs.WriteAtomic(filepath.Join(dir, l.PaneUUID+".prompt.sh"), []byte(strings.Join(l.Prompt, "\n")+"\n")); err != nil {
		return err
	}
	if l.Agent != nil {
		b, _ := json.Marshal(l)
		if err := fs.WriteAtomic(filepath.Join(dir, l.PaneUUID+".launch.json"), b); err != nil {
			return err
		}
	}
	// The .sh is written last: its existence is what lets the shell adopt the identity.
	return fs.WriteAtomic(filepath.Join(dir, l.PaneUUID+".sh"), []byte(script))
}

// sortedLaunchUUIDs is used by run-all.
func sortedLaunchUUIDs(p *restore.Plan) []string {
	var out []string
	for _, l := range p.Launches {
		out = append(out, l.PaneUUID)
	}
	sort.Strings(out)
	return out
}
