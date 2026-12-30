package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/snapshot"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

type evKind int

const (
	evFS evKind = iota
	evPower
	evTerm
	evTermUp
	evTermDown
	evRestoreDone
)

type event struct {
	kind  evKind
	path  string
	power ports.PowerEvent
	term  ports.Event
	done  chan struct{}
	clean bool
	err   error
}

// DaemonStatus is written to status.json for `lazarus status`.
type DaemonStatus struct {
	PID          int       `json:"pid"`
	StartedAt    time.Time `json:"started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Snapshots    int       `json:"snapshots"`
	BytesWritten int64     `json:"bytes_written"`
	Wakeups      int       `json:"wakeups"`
	CPUUser      float64   `json:"cpu_user_s"`
	CPUSys       float64   `json:"cpu_sys_s"`
	RSSKB        int64     `json:"max_rss_kb"`
	Tick         string    `json:"tick"`
	Power        string    `json:"power"`
	Terminal     string    `json:"terminal"`
	LastError    string    `json:"last_error,omitempty"`
	Warnings     []string  `json:"warnings,omitempty"`
}

// Daemon runs the event loop until SIGTERM/SIGINT (§7.2).
func (a *App) Daemon(ctx context.Context) error {
	debug.SetMemoryLimit(10 << 20)
	a.SecretsInChild = a.P.OS == "darwin"
	debug.SetGCPercent(50)
	if err := a.L.EnsureDirs(); err != nil {
		return err
	}
	lk, err := fs.LockFile(a.L.DaemonLock(), 0)
	if err != nil {
		fmt.Fprintln(a.Err, "lazarus daemon already running")
		return nil
	}
	defer func() { _ = lk.Unlock() }()
	lk.WriteLockOwner()
	a.refreshTmuxConf()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

	evs := make(chan event, 128)
	send := func(e event) {
		select {
		case evs <- e:
		default: // loop is busy and the queue is full: a dirty flag is already pending
		}
	}
	col := NewCollector(a)
	term, scroll, sockPath := a.newTerminal()
	termUp := false
	col.Term, col.TermScroll = term, scroll
	col.TermUp = func() bool { return termUp }
	eng := snapshot.NewEngine()
	st := DaemonStatus{PID: os.Getpid(), StartedAt: a.Now()}
	power, _ := a.P.Power.Status()
	st.Power = powerString(power)

	// Pane and shell files are NOT watched: the hooks write them durably themselves, restore always
	// reads the newest ones (D6), and with many busy agents watching them would wake the daemon
	// hundreds of times an hour. Snapshots copy them on ticks and structural changes.
	watch := []string{a.L.DirtyDir()}
	if sockPath != "" {
		watch = append(watch, sockPath)
	}
	go func() {
		err := a.P.Watch.Watch(ctx, watch, func(p string) { send(event{kind: evFS, path: p}) })
		if err != nil {
			a.Log.Error("fswatch stopped", "err", err)
		}
	}()
	go func() {
		err := a.P.Power.Subscribe(ctx, func(pe ports.PowerEvent) {
			if pe.Kind == ports.PowerWillSleep {
				done := make(chan struct{})
				select {
				case evs <- event{kind: evPower, power: pe, done: done}:
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
					return
				}
				select {
				case <-done:
				case <-time.After(4 * time.Second):
				case <-ctx.Done():
				}
				return
			}
			send(event{kind: evPower, power: pe})
		})
		if err != nil {
			a.Log.Warn("power events unavailable", "err", err)
		}
	}()
	var termCancel context.CancelFunc
	connectTerm := func() {
		if term == nil || termUp || termCancel != nil {
			return
		}
		tctx, tc := context.WithCancel(ctx)
		termCancel = tc
		go func() {
			if !term.Available(tctx) {
				send(event{kind: evTermDown, err: fmt.Errorf("terminal API not available")})
				return
			}
			send(event{kind: evTermUp})
			terminated := 0
			err := term.Subscribe(tctx, func(e ports.Event) {
				if e.Kind == "terminated" {
					terminated++
				}
				send(event{kind: evTerm, term: e})
			})
			send(event{kind: evTermDown, err: err, clean: terminated > 0})
		}()
	}
	connectTerm()

	nextTick := a.Now().Add(a.Cfg.TickFor(power))
	lastCleanup := time.Time{}
	sleepArmed := time.Time{}
	termSeenAt := time.Time{}
	notifiedPending := false
	lastDisconnectClean := true
	restoring := false
	eng.Mark(snapshot.Dirty{Full: true, Scroll: true}, a.Now())

	save := func(d snapshot.Dirty) {
		res, err := col.SaveNow(ctx, d)
		if err != nil {
			st.LastError = err.Error()
			a.Log.Warn("snapshot failed", "err", err)
			return
		}
		st.LastError = ""
		if !res.Unchanged {
			st.Snapshots++
			st.BytesWritten += int64(col.LastBytes)
		}
		// Give the snapshot's temporary memory back to the OS right away (a small GC; saves are rare),
		// so idle RSS stays low.
		debug.FreeOSMemory()
	}
	writeStatus := func() {
		st.UpdatedAt = a.Now()
		var ru syscall.Rusage
		if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
			st.CPUUser = float64(ru.Utime.Sec) + float64(ru.Utime.Usec)/1e6
			st.CPUSys = float64(ru.Stime.Sec) + float64(ru.Stime.Usec)/1e6
			st.RSSKB = rssKB(ru.Maxrss)
		}
		st.Tick = a.Cfg.TickFor(power).String()
		b, _ := json.Marshal(st)
		_ = fs.WriteAtomicNoSync(a.L.StatusFile(), b)
	}
	startRestore := func(o RestoreOpts) {
		if restoring {
			return
		}
		restoring = true
		o.Term, o.Auto = term, true
		go func() {
			_, err := a.Restore(ctx, o)
			send(event{kind: evRestoreDone, err: err})
		}()
	}
	onTermUp := func() {
		termUp = true
		termSeenAt = a.Now()
		st.Terminal = term.Name() + " connected"
		eng.Mark(snapshot.Dirty{Terminal: true, Full: true}, a.Now())
		if a.UpdatePendingPointer() != "" {
			startRestore(RestoreOpts{})
			return
		}
		_, metas := a.Metas()
		if len(policy.SameBootCandidates(metas, a.BootID())) == 0 || lastDisconnectClean && a.Cfg.RestoreOnCleanQuit == "never" {
			return
		}
		if !lastDisconnectClean || a.Cfg.RestoreOnCleanQuit == "always" {
			if sameBootNeeded(a) {
				startRestore(RestoreOpts{SameBoot: true})
			}
			return
		}
		if sameBootNeeded(a) {
			_ = a.P.Notify.Notify("Lazarus", "Your previous terminal layout can be restored — run `lazarus restore`")
		}
	}
	lastDisconnectClean = true

	for {
		var now time.Time // set when the loop wakes up
		wake := nextTick
		if due, ok := eng.Due(); ok && due.Before(wake) {
			wake = due
		}
		if !sleepArmed.IsZero() && sleepArmed.Before(wake) {
			wake = sleepArmed
		}
		if !termSeenAt.IsZero() && !notifiedPending {
			if t := termSeenAt.Add(2 * time.Minute); t.Before(wake) {
				wake = t
			}
		}
		timer := time.NewTimer(time.Until(wake))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case s := <-sigs:
			timer.Stop()
			a.Log.Warn("daemon stopping", "signal", s.String())
			save(snapshot.Dirty{Full: true, Scroll: true})
			writeStatus()
			return nil
		case e := <-evs:
			timer.Stop()
			now = a.Now()
			st.Wakeups++
			a.Log.Debug("wake: event", "kind", int(e.kind), "path", e.path, "power", e.power.Kind)
			switch e.kind {
			case evFS:
				d := snapshot.Dirty{}
				switch {
				case strings.HasPrefix(e.path, a.L.PanesDir()):
					d.Panes = true
				case strings.HasPrefix(e.path, a.L.ShellDir()):
					d.Shells = true
				case strings.HasPrefix(e.path, a.L.DirtyDir()):
					d.Tmux = a.consumeDirtyFlags()
				case sockPath != "" && (e.path == sockPath || strings.HasPrefix(sockPath, e.path)):
					if _, err := os.Stat(sockPath); err == nil {
						connectTerm()
					}
				}
				eng.Mark(d, now)
			case evPower:
				old := power
				power = e.power.Status
				st.Power = powerString(power)
				switch e.power.Kind {
				case ports.PowerWillSleep:
					save(snapshot.Dirty{Full: true, Scroll: true})
					writeStatus()
				case ports.PowerDidWake:
					eng.Mark(snapshot.Dirty{Full: true}, now)
				case ports.PowerChanged:
					if old.OnAC != power.OnAC {
						eng.Mark(snapshot.Dirty{Full: true, Scroll: true}, now)
					}
					if a.Cfg.ShouldSleep(power) && sleepArmed.IsZero() {
						save(snapshot.Dirty{Full: true, Scroll: true})
						_ = a.P.Notify.Notify("Lazarus: battery almost empty",
							"Everything is saved. Sleeping in 30 s to keep your sessions alive — `lazarus hold` to cancel.")
						_ = os.Remove(a.L.HoldFile())
						sleepArmed = now.Add(a.sleepDelay())
					}
					if !a.Cfg.ShouldSleep(power) {
						sleepArmed = time.Time{}
					}
				}
				if t := now.Add(a.Cfg.TickFor(power)); t.Before(nextTick) {
					nextTick = t
				}
				if e.done != nil {
					close(e.done)
				}
			case evTerm:
				switch e.term.Kind {
				case "layout", "session", "terminated":
					eng.Mark(snapshot.Dirty{Terminal: true}, now)
				default: // focus, titles, cwd: batched (≤ 1 snapshot per 30 s)
					eng.Mark(snapshot.Dirty{TerminalSoft: true}, now)
				}
			case evTermUp:
				onTermUp()
			case evTermDown:
				if termUp {
					lastDisconnectClean = e.clean
					st.Terminal = "disconnected"
				} else if e.err != nil {
					st.Terminal = "unavailable: " + e.err.Error()
				}
				termUp = false
				if termCancel != nil {
					termCancel()
					termCancel = nil
				}
			case evRestoreDone:
				restoring = false
				if e.err != nil && e.err != ErrNothingToRestore {
					st.Warnings = append(st.Warnings, "restore: "+e.err.Error())
					a.Log.Warn("restore failed", "err", e.err)
				}
				eng.Mark(snapshot.Dirty{Full: true}, now)
			}
		case <-timer.C:
			now = a.Now()
			st.Wakeups++
			a.Log.Debug("wake: timer", "tick_due", !now.Before(nextTick))
			if !sleepArmed.IsZero() && !now.Before(sleepArmed) {
				sleepArmed = time.Time{}
				if _, err := os.Stat(a.L.HoldFile()); err != nil && a.Cfg.ShouldSleep(power) {
					save(snapshot.Dirty{Full: true, Scroll: true})
					if err := a.P.Power.SleepNow(); err != nil {
						a.Log.Warn("sleep failed", "err", err)
					}
				}
			}
			if !termSeenAt.IsZero() && !notifiedPending && now.Sub(termSeenAt) >= 2*time.Minute {
				notifiedPending = true
				if a.UpdatePendingPointer() != "" && !restoring {
					_ = a.P.Notify.Notify("Lazarus", "Lazarus has an unrestored session — run `lazarus restore`")
				}
			}
			if !now.Before(nextTick) {
				nextTick = now.Add(a.Cfg.TickFor(power))
				// The tick saves right away (no extra debounce wakeup), together with anything pending.
				eng.Mark(snapshot.Dirty{Scroll: true}, now)
				save(eng.Take(now))
				writeStatus()
				if term != nil && !termUp {
					if _, err := os.Stat(sockPath); err == nil {
						connectTerm()
					}
				}
				if now.Sub(lastCleanup) > 24*time.Hour {
					lastCleanup = now
					a.Cleanup()
					col.prune()
				}
			}
			if due, ok := eng.Due(); ok && !now.Before(due) {
				d := eng.Take(now)
				save(d)
				writeStatus()
			}
		}
	}
}

func sameBootNeeded(a *App) bool {
	// Only restore the terminal if a snapshot from this boot had terminal windows.
	_, metas := a.Metas()
	c := policy.SameBootCandidates(metas, a.BootID())
	return len(c) > 0
}

func powerString(p policy.PowerStatus) string {
	switch {
	case !p.HasBattery:
		return "AC (no battery)"
	case p.OnAC:
		return fmt.Sprintf("AC, %d%%", p.Percent)
	default:
		return fmt.Sprintf("battery %d%%", p.Percent)
	}
}

// consumeDirtyFlags reads and removes tmux dirty flags; returns the dirty sockets.
func (a *App) consumeDirtyFlags() map[string]bool {
	out := map[string]bool{}
	ents, _ := os.ReadDir(a.L.DirtyDir())
	for _, e := range ents {
		p := filepath.Join(a.L.DirtyDir(), e.Name())
		b, err := os.ReadFile(p) // #nosec G304
		_ = os.Remove(p)
		if err != nil {
			continue
		}
		if s := strings.TrimSpace(string(b)); s != "" {
			out[canon(s)] = true
		} else {
			out["*"] = true
		}
	}
	return out
}

// sleepDelay is the cancellable wait before Layer 0 sleep (§12).
func (a *App) sleepDelay() time.Duration {
	if a.SleepDelay > 0 {
		return a.SleepDelay
	}
	return 30 * time.Second
}

// refreshTmuxConf rewrites Lazarus's own tmux.conf (only if installed) when an upgrade changed
// it, so new tmux servers get the current hooks without a reinstall.
func (a *App) refreshTmuxConf() {
	cur, err := os.ReadFile(a.L.TmuxConf())
	if err != nil {
		return
	}
	if want := a.TmuxConf(); string(cur) != want {
		if err := fs.WriteAtomic(a.L.TmuxConf(), []byte(want)); err != nil {
			a.Log.Warn("tmux.conf refresh", "err", err)
		}
	}
}
