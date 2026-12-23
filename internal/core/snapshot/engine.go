package snapshot

import "time"

// Dirty says which sections changed.
type Dirty struct {
	Terminal bool
	// TerminalSoft is a terminal change that doesn't alter the layout (focus, titles): it is
	// batched like agent activity instead of saved within 500 ms.
	TerminalSoft bool
	Panes        bool
	Shells       bool
	Scroll       bool
	Full         bool
	Tmux         map[string]bool // socket → dirty
}

// Any reports whether anything is dirty.
func (d Dirty) Any() bool {
	return d.Terminal || d.TerminalSoft || d.Panes || d.Shells || d.Scroll || d.Full || len(d.Tmux) > 0
}

// Structural reports whether layout/names changed (saved promptly) as opposed to
// agent activity or shell state (also saved by the hooks themselves, so batched).
func (d Dirty) Structural() bool { return d.Terminal || d.Full || len(d.Tmux) > 0 || d.Scroll }

func (d *Dirty) merge(o Dirty) {
	d.Terminal = d.Terminal || o.Terminal
	d.TerminalSoft = d.TerminalSoft || o.TerminalSoft
	d.Panes = d.Panes || o.Panes
	d.Shells = d.Shells || o.Shells
	d.Scroll = d.Scroll || o.Scroll
	d.Full = d.Full || o.Full
	for k := range o.Tmux {
		if d.Tmux == nil {
			d.Tmux = map[string]bool{}
		}
		d.Tmux[k] = true
	}
}

// Engine combines changes arriving close together (§7.3) and rate-limits activity-only snapshots.
type Engine struct {
	Debounce    time.Duration // 500 ms
	ActivityMin time.Duration // min gap between activity-only snapshots
	dirty       Dirty
	first       time.Time
	lastWrite   time.Time
}

// NewEngine returns an engine with the default timings.
func NewEngine() *Engine {
	return &Engine{Debounce: 500 * time.Millisecond, ActivityMin: 30 * time.Second}
}

// Mark records changes.
func (e *Engine) Mark(d Dirty, now time.Time) {
	if !d.Any() {
		return
	}
	if !e.dirty.Any() {
		e.first = now
	}
	e.dirty.merge(d)
}

// Due returns when the next snapshot should run, and false if nothing is pending.
func (e *Engine) Due() (time.Time, bool) {
	if !e.dirty.Any() {
		return time.Time{}, false
	}
	at := e.first.Add(e.Debounce)
	if !e.dirty.Structural() {
		if t := e.lastWrite.Add(e.ActivityMin); t.After(at) {
			at = t
		}
	}
	return at, true
}

// Take returns and clears the dirty set; call when Due has passed.
func (e *Engine) Take(now time.Time) Dirty {
	d := e.dirty
	e.dirty = Dirty{}
	e.lastWrite = now
	return d
}
