package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/agent/claudecode"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/resume"
	"github.com/mr-vaibh/lazarus/internal/core/snapshot"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// Collector gathers state and writes snapshots. It caches the last result of every section so
// only dirty sections are queried again (§7.3).
type Collector struct {
	a          *App
	Term       ports.Terminal
	TermScroll ports.ScrollReader
	TermUp     func() bool
	mux        map[string]model.MuxState
	term       *model.TerminalState
	scrollSig  map[string]string
	scrollRef  map[string]*model.Scroll
	prev       *fs.Manifest
	// Stats for status/bench.
	LastBytes int
	Writes    int
	LastErr   error
}

// NewCollector returns a collector.
func NewCollector(a *App) *Collector {
	return &Collector{a: a, mux: map[string]model.MuxState{}, scrollSig: map[string]string{}, scrollRef: map[string]*model.Scroll{}}
}

// Collect builds a snapshot, querying only dirty sections.
func (c *Collector) Collect(ctx context.Context, d snapshot.Dirty) (*model.Snapshot, error) {
	a := c.a
	now := a.Now()
	servers, err := a.Tmux.Servers(ctx)
	if err != nil {
		a.Log.Warn("tmux servers", "err", err)
	}
	live := map[string]bool{}
	for _, s := range servers {
		live[s] = true
		_, cached := c.mux[s]
		if d.Full || d.Tmux[s] || d.Tmux["*"] || !cached {
			ms, err := a.Tmux.Snapshot(ctx, s)
			if err != nil {
				a.Log.Warn("tmux snapshot", "socket", s, "err", err)
				continue
			}
			c.mux[s] = ms
		}
	}
	for s := range c.mux {
		if !live[s] {
			delete(c.mux, s)
		}
	}
	termUp := c.Term != nil && (c.TermUp == nil || c.TermUp())
	if termUp && (d.Full || d.Terminal || d.TerminalSoft || c.term == nil) {
		ts, err := c.Term.Snapshot(ctx)
		if err != nil {
			a.Log.Warn("terminal snapshot", "err", err)
		} else {
			filterWindows(&ts, os.Getenv("LAZARUS_TERMINAL_WINDOWS"))
			stripAutoNames(&ts)
			c.term = &ts
		}
	}
	if !termUp {
		c.term = nil
	}
	procs, err := a.P.Procs.Table()
	if err != nil {
		return nil, fmt.Errorf("process table: %w", err)
	}
	in := snapshot.Inputs{
		ID: NewSnapshotID(now), BootID: a.BootID(), Now: now, TerminalRunning: termUp,
		Terminal: c.term, PaneFiles: a.ReadPaneFiles(), ShellFiles: a.ReadShellFiles(), Procs: procs,
		Argv: func(pid int) []string {
			v, _ := a.P.Procs.Args(pid)
			return v
		},
		Cwd: func(pid int) string {
			v, _ := a.P.Procs.Cwd(pid)
			return v
		},
		Children: func(pid int) []model.Process {
			v, _ := a.P.Procs.Children(pid)
			return v
		},
		Canon: canon,
		ClaudeSession: func(pid int, started time.Time, argv []string) (*model.ClaudeSession, string) {
			return claudecode.FromRegistry(claudecode.Dir(), pid, started, argv)
		},
	}
	in.Host, _ = os.Hostname()
	for _, s := range servers {
		if m, ok := c.mux[s]; ok {
			in.Mux = append(in.Mux, m)
		}
	}
	snap := snapshot.Merge(in)
	if d.Scroll || d.Full {
		c.captureScroll(ctx, snap)
	}
	c.applyScrollRefs(snap)
	return snap, nil
}

func (c *Collector) captureScroll(ctx context.Context, snap *model.Snapshot) {
	a := c.a
	n := a.Cfg.ScrollbackLines
	for mi := range snap.Mux {
		m := &snap.Mux[mi]
		sigs, err := a.Tmux.PaneSigs(ctx, m.Socket)
		if err != nil {
			continue
		}
		var changed []string
		seen := map[string]bool{}
		for _, se := range m.Sessions {
			for _, w := range se.Windows {
				for _, p := range w.Panes {
					if sig := sigs[p.ID]; sig != "" && c.scrollSig[m.Socket+"|"+p.ID] != sig && !seen[p.ID] {
						seen[p.ID] = true
						changed = append(changed, p.ID)
					}
				}
			}
		}
		texts, _ := a.Tmux.CaptureMany(ctx, m.Socket, changed, n)
		for _, pid := range changed {
			text, ok := texts[pid]
			if !ok {
				continue
			}
			key, sig := m.Socket+"|"+pid, sigs[pid]
			ref, wrote, err := fs.PutScroll(a.L.ScrollDir(), resume.MaskText(text), sig)
			if err != nil {
				a.Log.Warn("scroll store", "err", err)
				continue
			}
			c.LastBytes += wrote
			c.scrollSig[key], c.scrollRef[key] = sig, ref
		}
	}
	if snap.Terminal == nil || c.TermScroll == nil {
		return
	}
	for _, w := range snap.Terminal.Windows {
		for _, t := range w.Tabs {
			for _, l := range t.Root.Leaves() {
				if l.TmuxSession != "" || t.TmuxCC {
					continue // tmux has its own scrollback
				}
				key := "term|" + l.ID
				sig, err := c.TermScroll.LineCount(ctx, l.ID)
				if err != nil || sig == c.scrollSig[key] {
					continue
				}
				text, err := c.TermScroll.Lines(ctx, l.ID, n)
				if err != nil {
					continue
				}
				text = resume.MaskText(text)
				ref, wrote, err := fs.PutScroll(a.L.ScrollDir(), text, sig)
				if err != nil {
					continue
				}
				c.LastBytes += wrote
				c.scrollSig[key], c.scrollRef[key] = sig, ref
			}
		}
	}
}

func (c *Collector) applyScrollRefs(snap *model.Snapshot) {
	keep := map[string]bool{}
	for mi := range snap.Mux {
		m := &snap.Mux[mi]
		for si := range m.Sessions {
			for wi := range m.Sessions[si].Windows {
				w := &m.Sessions[si].Windows[wi]
				for pi := range w.Panes {
					key := m.Socket + "|" + w.Panes[pi].ID
					keep[key] = true
					w.Panes[pi].Scroll = c.scrollRef[key]
				}
			}
		}
	}
	if snap.Terminal != nil {
		for _, w := range snap.Terminal.Windows {
			for _, t := range w.Tabs {
				for _, l := range t.Root.Leaves() {
					key := "term|" + l.ID
					keep[key] = true
					l.Scroll = c.scrollRef[key]
				}
			}
		}
	}
	for k := range c.scrollRef {
		if !keep[k] {
			delete(c.scrollRef, k)
			delete(c.scrollSig, k)
		}
	}
}

// LiveScrollChunks returns chunks referenced by the in-memory cache (protected from GC).
func (c *Collector) LiveScrollChunks() map[string]bool {
	out := map[string]bool{}
	for _, r := range c.scrollRef {
		for _, ch := range r.Chunks {
			out[ch] = true
		}
	}
	return out
}

// SaveNow collects and writes a snapshot (skipped if nothing changed).
func (c *Collector) SaveNow(ctx context.Context, d snapshot.Dirty) (fs.SaveResult, error) {
	a := c.a
	if _, err := os.Stat(a.L.PausedFile()); err == nil {
		return fs.SaveResult{Unchanged: true}, nil
	}
	if err := a.L.EnsureDirs(); err != nil {
		return fs.SaveResult{}, err
	}
	c.LastBytes = 0
	snap, err := c.Collect(ctx, d)
	if err != nil {
		c.LastErr = err
		return fs.SaveResult{}, err
	}
	if c.prev == nil {
		if id := fs.ReadPointer(a.L.LatestFile()); id != "" {
			c.prev, _ = a.Store().ReadManifest(id)
		}
	}
	if len(snap.Mux) == 0 && snap.Terminal == nil {
		// Nothing to restore (e.g. right after boot, before the terminal starts): don't write
		// an empty snapshot.
		return fs.SaveResult{Unchanged: true}, nil
	}
	res, err := a.Store().Save(snap, c.prev)
	if err != nil {
		c.LastErr = err
		return res, err
	}
	c.LastErr = nil
	if !res.Unchanged {
		m := res.Manifest
		c.prev = &m
		c.Writes++
		c.LastBytes += res.BytesWritten
		if c.Writes%10 == 1 {
			c.pruneManifests()
		}
		a.UpdatePendingPointer()
	}
	return res, nil
}

// pruneManifests drops the oldest snapshot manifests beyond keep_snapshots (never pending ones).
// It only lists and deletes small files; blob GC runs in the daily cleanup.
func (c *Collector) pruneManifests() {
	a := c.a
	ms, metas := a.Metas()
	protect := policy.Protected(metas, a.BootID())
	if c.prev != nil {
		protect[c.prev.ID] = true
	}
	a.Store().Prune(ms, protect)
}

// prune drops old snapshots (never the pending ones) and unreferenced blobs (daily cleanup).
func (c *Collector) prune() {
	a := c.a
	ms, metas := a.Metas()
	protect := policy.Protected(metas, a.BootID())
	if c.prev != nil {
		protect[c.prev.ID] = true
	}
	deleted := a.Store().Prune(ms, protect)
	if len(deleted) == 0 && c.Writes > 1 {
		return
	}
	ms, _ = a.Store().List()
	var snaps []*model.Snapshot
	var keptMs []fs.Manifest
	unreadableProtected := false
	for i := range ms {
		s, err := a.Store().Assemble(&ms[i])
		if err == nil {
			snaps = append(snaps, s)
			keptMs = append(keptMs, ms[i])
			continue
		}
		a.Log.Warn("snapshot unreadable during gc", "id", ms[i].ID, "err", err)
		if protect[ms[i].ID] {
			unreadableProtected = true
			keptMs = append(keptMs, ms[i])
			continue
		}
		// An unreadable snapshot that nothing protects can never be restored: drop it so it
		// doesn't block cleanup forever.
		_ = os.Remove(filepath.Join(a.L.SnapshotsDir(), ms[i].ID+".json"))
	}
	if unreadableProtected {
		a.Store().GCSections(keptMs)
		return
	}
	_, _ = a.Store().GCBlobs(snaps, keptMs, c.LiveScrollChunks())
}

// lastSnapshotAge returns the age of the newest snapshot.
func (a *App) lastSnapshotAge() (time.Duration, string) {
	id := fs.ReadPointer(a.L.LatestFile())
	if id == "" {
		return -1, ""
	}
	m, err := a.Store().ReadManifest(id)
	if err != nil {
		return -1, id
	}
	t, err := time.Parse("2006-01-02T15:04:05.000Z07:00", m.CreatedAt)
	if err != nil {
		return -1, id
	}
	return a.Now().Sub(t), id
}

// filterWindows keeps only the listed window ids (tests: never snapshot the owner's windows).
func filterWindows(ts *model.TerminalState, ids string) {
	if ids == "" {
		return
	}
	keep := map[string]bool{}
	for _, id := range strings.Split(ids, ",") {
		keep[strings.TrimSpace(id)] = true
	}
	out := ts.Windows[:0]
	for _, w := range ts.Windows {
		if keep[w.ID] {
			out = append(out, w)
		}
	}
	ts.Windows = out
}

// stripAutoNames drops automatic session names: they are never restored (automatic titles stay
// automatic) and programs like Claude Code animate them, which would make every snapshot differ.
func stripAutoNames(ts *model.TerminalState) {
	for _, w := range ts.Windows {
		for _, t := range w.Tabs {
			for _, l := range t.Root.Leaves() {
				l.AutoName = ""
			}
		}
	}
}
