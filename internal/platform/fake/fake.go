// Package fake implements every port in memory so the daemon and restore run in tests
// without a real OS, terminal or secret store (§8.4).
package fake

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/platform"
)

// Procs is an in-memory process table.
type Procs struct {
	mu    sync.Mutex
	Procs map[int]model.Process
	TTYs  map[int]string // pid → tty
	FG    map[string]int // tty → foreground pgid
}

// NewProcs returns an empty table.
func NewProcs() *Procs {
	return &Procs{Procs: map[int]model.Process{}, TTYs: map[int]string{}, FG: map[string]int{}}
}

// Add registers a process.
func (p *Procs) Add(pr model.Process, tty string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pr.PGID == 0 {
		pr.PGID = pr.PID
	}
	p.Procs[pr.PID] = pr
	if tty != "" {
		p.TTYs[pr.PID] = tty
	}
}

// Kill removes a process.
func (p *Procs) Kill(pid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.Procs, pid)
}

func (p *Procs) get(pid int) (model.Process, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pr, ok := p.Procs[pid]
	if !ok {
		return pr, os.ErrNotExist
	}
	return pr, nil
}

// Args implements ports.Procs.
func (p *Procs) Args(pid int) ([]string, error) { pr, err := p.get(pid); return pr.Argv, err }

// Cwd implements ports.Procs.
func (p *Procs) Cwd(pid int) (string, error) { pr, err := p.get(pid); return pr.Cwd, err }

// Env implements ports.Procs.
func (p *Procs) Env(pid int) ([]string, error) {
	pr, err := p.get(pid)
	var out []string
	for k, v := range pr.Env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out, err
}

// Children implements ports.Procs.
func (p *Procs) Children(pid int) ([]model.Process, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []model.Process
	var walk func(int)
	walk = func(pp int) {
		for _, c := range p.Procs {
			if c.PPID == pp {
				out = append(out, c)
				walk(c.PID)
			}
		}
	}
	walk(pid)
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

// ForegroundOf implements ports.Procs.
func (p *Procs) ForegroundOf(tty string) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if g, ok := p.FG[tty]; ok {
		return g, nil
	}
	return 0, os.ErrNotExist
}

// Alive implements ports.Procs.
func (p *Procs) Alive(pid int) bool { _, err := p.get(pid); return err == nil }

// Parent implements ports.Procs.
func (p *Procs) Parent(pid int) (int, error) { pr, err := p.get(pid); return pr.PPID, err }

// StartTime implements ports.Procs.
func (p *Procs) StartTime(pid int) (time.Time, error) {
	pr, err := p.get(pid)
	return pr.StartedAt, err
}

// Table implements ports.Procs.
func (p *Procs) Table() ([]model.ProcEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []model.ProcEntry
	for _, pr := range p.Procs {
		comm := ""
		if len(pr.Argv) > 0 {
			comm = pr.Argv[0]
			if i := strings.LastIndexByte(comm, '/'); i >= 0 {
				comm = comm[i+1:]
			}
		}
		tty := p.TTYs[pr.PID]
		out = append(out, model.ProcEntry{PID: pr.PID, PPID: pr.PPID, PGID: pr.PGID, TPGID: p.FG[tty], TTY: tty,
			Comm: comm, StartedAt: pr.StartedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

// Cloner copies files (no copy-on-write).
type Cloner struct{}

// Clone implements ports.Cloner.
func (Cloner) Clone(src, dst string) error {
	b, err := os.ReadFile(src) // #nosec G304 -- test helper
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// Power is a scriptable battery.
type Power struct {
	mu     sync.Mutex
	St     policy.PowerStatus
	subs   []func(ports.PowerEvent)
	Sleeps int
}

// Status implements ports.Power.
func (p *Power) Status() (policy.PowerStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.St, nil
}

// Subscribe implements ports.Power; blocks until ctx is done.
func (p *Power) Subscribe(ctx context.Context, fn func(ports.PowerEvent)) error {
	p.mu.Lock()
	p.subs = append(p.subs, fn)
	p.mu.Unlock()
	<-ctx.Done()
	return nil
}

// Emit sends an event to subscribers.
func (p *Power) Emit(e ports.PowerEvent) {
	p.mu.Lock()
	if e.Kind == ports.PowerChanged {
		p.St = e.Status
	}
	subs := append([]func(ports.PowerEvent){}, p.subs...)
	p.mu.Unlock()
	for _, f := range subs {
		f(e)
	}
}

// SleepCount returns how many times SleepNow was called.
func (p *Power) SleepCount() int { p.mu.Lock(); defer p.mu.Unlock(); return p.Sleeps }

// SleepNow implements ports.Power (counts calls).
func (p *Power) SleepNow() error { p.mu.Lock(); defer p.mu.Unlock(); p.Sleeps++; return nil }

// Secrets is an in-memory secret store.
type Secrets struct {
	mu sync.Mutex
	M  map[string]string
}

// NewSecrets returns an empty store.
func NewSecrets() *Secrets { return &Secrets{M: map[string]string{}} }

// Put implements ports.Secrets.
func (s *Secrets) Put(k, v string) error { s.mu.Lock(); defer s.mu.Unlock(); s.M[k] = v; return nil }

// Get implements ports.Secrets.
func (s *Secrets) Get(k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.M[k]
	if !ok {
		return "", os.ErrNotExist
	}
	return v, nil
}

// Delete implements ports.Secrets.
func (s *Secrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.M, k)
	return nil
}

// List returns keys with prefix.
func (s *Secrets) List(prefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.M {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// FSWatch delivers events only when Trigger is called.
type FSWatch struct {
	mu  sync.Mutex
	fns []func(string)
}

// Watch implements ports.FSWatch; blocks until ctx is done.
func (w *FSWatch) Watch(ctx context.Context, _ []string, fn func(string)) error {
	w.mu.Lock()
	w.fns = append(w.fns, fn)
	w.mu.Unlock()
	<-ctx.Done()
	return nil
}

// Trigger reports a change of path.
func (w *FSWatch) Trigger(path string) {
	w.mu.Lock()
	fns := append([]func(string){}, w.fns...)
	w.mu.Unlock()
	for _, f := range fns {
		f(path)
	}
}

// Notifier records notifications.
type Notifier struct {
	mu   sync.Mutex
	Sent []string
}

// All returns a copy of sent notifications.
func (n *Notifier) All() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.Sent...)
}

// Notify implements ports.Notifier.
func (n *Notifier) Notify(title, body string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.Sent = append(n.Sent, title+": "+body)
	return nil
}

// System has a fixed boot.
type System struct {
	ID   string
	Boot time.Time
}

// BootID implements ports.System.
func (s System) BootID() (string, error) { return s.ID, nil }

// BootTime implements ports.System.
func (s System) BootTime() (time.Time, error) { return s.Boot, nil }

// Service records install state.
type Service struct {
	mu        sync.Mutex
	Installed bool
}

// Install implements ports.Service.
func (s *Service) Install() error { s.mu.Lock(); defer s.mu.Unlock(); s.Installed = true; return nil }

// Uninstall implements ports.Service.
func (s *Service) Uninstall() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Installed = false
	return nil
}

// Status implements ports.Service.
func (s *Service) Status() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Installed {
		return "running (fake)", nil
	}
	return "not installed", nil
}

// Terminal is an in-memory terminal app.
type Terminal struct {
	mu      sync.Mutex
	Up      bool
	State   model.TerminalState
	Applied []restore.TerminalAction
	Texts   map[string]string
}

// SetUp marks the terminal running or not.
func (t *Terminal) SetUp(up bool) { t.mu.Lock(); defer t.mu.Unlock(); t.Up = up }

// Actions returns a copy of the applied actions.
func (t *Terminal) Actions() []restore.TerminalAction {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]restore.TerminalAction(nil), t.Applied...)
}

// Name implements ports.Terminal.
func (t *Terminal) Name() string { return "fake" }

// Available implements ports.Terminal.
func (t *Terminal) Available(context.Context) bool { t.mu.Lock(); defer t.mu.Unlock(); return t.Up }

// Snapshot implements ports.Terminal.
func (t *Terminal) Snapshot(context.Context) (model.TerminalState, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.Up {
		return model.TerminalState{}, errors.New("terminal down")
	}
	return t.State, nil
}

// Subscribe implements ports.Terminal; blocks until ctx is done.
func (t *Terminal) Subscribe(ctx context.Context, _ func(ports.Event)) error {
	<-ctx.Done()
	return nil
}

// Apply implements ports.Terminal (records actions).
func (t *Terminal) Apply(_ context.Context, acts []restore.TerminalAction) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Applied = append(t.Applied, acts...)
	return nil
}

// SendText implements ports.Terminal.
func (t *Terminal) SendText(_ context.Context, ref, text string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Texts == nil {
		t.Texts = map[string]string{}
	}
	t.Texts[ref] += text
	return nil
}

// Compile-time checks.
var (
	_ ports.Procs    = (*Procs)(nil)
	_ ports.Cloner   = Cloner{}
	_ ports.Power    = (*Power)(nil)
	_ ports.Secrets  = (*Secrets)(nil)
	_ ports.FSWatch  = (*FSWatch)(nil)
	_ ports.Notifier = (*Notifier)(nil)
	_ ports.System   = System{}
	_ ports.Service  = (*Service)(nil)
	_ ports.Terminal = (*Terminal)(nil)
)

// Fakes groups the fakes behind a Bundle so tests can script them.
type Fakes struct {
	Procs    *Procs
	Power    *Power
	Secrets  *Secrets
	Watch    *FSWatch
	Notify   *Notifier
	Service  *Service
	Terminal *Terminal
}

// NewBundle returns a platform bundle backed entirely by fakes.
func NewBundle(bootID string, boot time.Time) (platform.Bundle, *Fakes) {
	f := &Fakes{Procs: NewProcs(), Power: &Power{St: policy.PowerStatus{OnAC: true, Percent: 100, HasBattery: true}},
		Secrets: NewSecrets(), Watch: &FSWatch{}, Notify: &Notifier{}, Service: &Service{}, Terminal: &Terminal{}}
	b := platform.Bundle{OS: "fake", Procs: f.Procs, Cloner: Cloner{}, Power: f.Power, Secrets: f.Secrets,
		SecretList: f.Secrets.List, Watch: f.Watch,
		Service: func(string, map[string]string) ports.Service { return f.Service },
		Notify:  f.Notify, System: System{ID: bootID, Boot: boot},
		SleepConfig: func() (map[string]string, error) { return map[string]string{"hibernatemode": "fake"}, nil }}
	return b, f
}
