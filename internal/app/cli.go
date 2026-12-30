package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/agent/claudecode"
	"github.com/mr-vaibh/lazarus/internal/adapters/shell/shellstate"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/core/snapshot"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

const usage = `lazarus — bring the terminal back after a hard power-off

  lazarus install                 service, Claude hooks, tmux line, shell line; backups; then doctor
  lazarus uninstall [--purge]     revert everything exactly from backups; --purge also deletes state and secrets
  lazarus doctor                  check every requirement; run a test restore so approval prompts appear now
  lazarus status                  daemon health, last snapshot age, pending?, counts, warnings, budgets
  lazarus snapshot                take one now
  lazarus list | show [id]        snapshots; readable tree
  lazarus restore [--from id] [--dry-run] [--only tmux|terminal] [--no-programs] [--no-continue]
  lazarus hold                    cancel pending auto-continue / auto-restart during the grace period
  lazarus run-all                 start every "ready to run" command from the last restore
  lazarus attach-all              tmux-only mode: open a terminal window per restored session
  lazarus files | recover <file> [--version N]
  lazarus pause | resume          stop/start capturing
  lazarus bench                   measure every budget
  lazarus --version
`

// Run executes a command line and returns the exit code.
func Run(args []string) int {
	if len(args) == 0 {
		fmt.Print(usage)
		return 2
	}
	a, err := New()
	if err != nil && args[0] != "doctor" && args[0] != "shell-init" {
		fmt.Fprintln(os.Stderr, "lazarus:", err)
		return 1
	}
	ctx := context.Background()
	if err := a.dispatch(ctx, args); err != nil {
		var ec exitCode
		if errors.As(err, &ec) {
			return int(ec)
		}
		fmt.Fprintln(a.Err, "lazarus:", err)
		return 1
	}
	return 0
}

type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func need(args []string, n int, what string) error {
	if len(args) < n {
		return fmt.Errorf("usage: lazarus %s", what)
	}
	return nil
}

func (a *App) dispatch(ctx context.Context, args []string) error {
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "--version", "version", "-v":
		fmt.Fprintf(a.Out, "lazarus %s (commit %s, schema %d)\n", Version, Commit, model.SchemaVersion)
	case "help", "-h", "--help":
		fmt.Fprint(a.Out, usage)
	case "daemon":
		return a.Daemon(ctx)
	case "snapshot":
		if f := os.Getenv("LAZARUS_CPUPROFILE"); f != "" {
			if out, err := os.Create(f); err == nil { // #nosec G304 -- developer profiling switch
				_ = pprof.StartCPUProfile(out)
				defer pprof.StopCPUProfile()
			}
		}
		col := NewCollector(a)
		t, sr, _ := a.newTerminal()
		if t != nil && t.Available(ctx) {
			col.Term, col.TermScroll = t, sr
		}
		res, err := col.SaveNow(ctx, snapshot.Dirty{Full: true, Scroll: true})
		if err != nil {
			return err
		}
		if res.Unchanged {
			fmt.Fprintln(a.Out, "nothing changed since", res.Manifest.ID)
		} else {
			fmt.Fprintf(a.Out, "snapshot %s (%d bytes written)\n", res.Manifest.ID, col.LastBytes)
		}
	case "restore":
		return a.cmdRestore(ctx, rest)
	case "list":
		return a.cmdList()
	case "show":
		return a.cmdShow(rest)
	case "status":
		return a.cmdStatus()
	case "hold":
		if err := a.writeHold(); err != nil {
			return err
		}
		fmt.Fprintln(a.Out, "held: automatic continues and restarts are cancelled; the restore itself still completes")
	case "pause":
		if err := fs.WriteAtomic(a.L.PausedFile(), []byte("paused\n")); err != nil {
			return err
		}
		fmt.Fprintln(a.Out, "capturing paused")
	case "resume":
		_ = os.Remove(a.L.PausedFile())
		fmt.Fprintln(a.Out, "capturing resumed")
	case "run-all":
		return a.cmdRunAll(ctx)
	case "attach-all":
		return a.cmdAttachAll(ctx)
	case "files":
		return a.cmdFiles()
	case "recover":
		return a.cmdRecover(rest)
	case "bench":
		return a.cmdBench(ctx, rest)
	case "install":
		return a.cmdInstall(ctx, rest)
	case "uninstall":
		return a.cmdUninstall(rest)
	case "doctor":
		return a.cmdDoctor(ctx, rest)
	// ---- internal ----
	case "shell-init":
		if err := need(rest, 1, "shell-init zsh|bash"); err != nil {
			return err
		}
		sh, ok := a.Shells(a.tmuxOnlyMode())[rest[0]]
		if !ok {
			return fmt.Errorf("unknown shell %q", rest[0])
		}
		type initer interface{ InitScript() string }
		fmt.Fprint(a.Out, sh.(initer).InitScript())
	case "secret":
		return a.cmdSecret(rest)
	case "launch-cmd":
		if err := need(rest, 1, "launch-cmd <uuid>"); err != nil {
			return err
		}
		s, err := a.LaunchCmd(rest[0])
		if err != nil {
			fmt.Fprintln(a.Err, "lazarus:", err)
			return exitCode(1)
		}
		fmt.Fprint(a.Out, s)
	case "gate":
		if err := need(rest, 1, "gate <uuid>"); err != nil {
			return err
		}
		return exitCodeOrNil(a.Gate(rest[0]))
	case "pane-exec":
		if err := need(rest, 1, "pane-exec <uuid>"); err != nil {
			return err
		}
		return a.PaneExec(rest[0])
	case "typeback":
		if err := need(rest, 2, "typeback <uuid> <session>"); err != nil {
			return err
		}
		return a.TypeBack(rest[0], rest[1])
	case "offer-restore":
		return a.cmdOfferRestore(ctx)
	default:
		fmt.Fprint(a.Err, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
	return nil
}

func exitCodeOrNil(c int) error {
	if c == 0 {
		return nil
	}
	return exitCode(c)
}

func (a *App) tmuxOnlyMode() bool {
	if a.Cfg.Terminal == "none" {
		return true
	}
	t, _, _ := a.newTerminal()
	return t == nil
}

func (a *App) cmdRestore(ctx context.Context, args []string) error {
	fl := flag.NewFlagSet("restore", flag.ContinueOnError)
	from := fl.String("from", "", "snapshot id")
	dry := fl.Bool("dry-run", false, "print the plan only")
	only := fl.String("only", "", "tmux|terminal")
	noProg := fl.Bool("no-programs", false, "don't start programs")
	noCont := fl.Bool("no-continue", false, "don't auto-continue agents")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *only != "" && *only != "tmux" && *only != "terminal" {
		return fmt.Errorf("--only must be tmux or terminal")
	}
	o := RestoreOpts{From: *from, DryRun: *dry, Only: *only, NoPrograms: *noProg, NoContinue: *noCont}
	if t, _, _ := a.newTerminal(); t != nil && t.Available(ctx) {
		o.Term = t
	}
	p, err := a.Restore(ctx, o)
	if err != nil {
		return err
	}
	restore.Print(a.Out, p)
	if !*dry && o.Term == nil && len(p.Commands) > 0 {
		fmt.Fprintln(a.Out, "\nThe terminal API is unavailable, so only tmux was restored. Commands to bring back each pane are listed above.")
	}
	return nil
}

func (a *App) cmdList() error {
	ms, err := a.Store().List()
	if err != nil {
		return err
	}
	pending := fs.ReadPointer(a.L.PendingFile())
	boot := a.BootID()
	for _, m := range ms {
		tag := ""
		if m.ID == pending {
			tag += " [pending]"
		}
		if m.RestoredInBoot != nil {
			tag += " [restored]"
		}
		if m.BootID == boot {
			tag += " [this boot]"
		}
		if m.TerminalRunning {
			tag += " [terminal]"
		}
		fmt.Fprintf(a.Out, "%s  %d sections%s\n", m.ID, len(m.Sections), tag)
	}
	return nil
}

func (a *App) cmdShow(args []string) error {
	id := fs.ReadPointer(a.L.LatestFile())
	if len(args) > 0 {
		id = args[0]
	}
	s, err := a.Store().Load(id)
	if err != nil {
		return err
	}
	w := a.Out
	fmt.Fprintf(w, "snapshot %s  (boot %s, %s, terminal running: %v)\n", s.ID, s.BootID, s.CreatedAt.Local().Format(time.RFC1123), s.TerminalRunning)
	prog := func(u string) string {
		var parts []string
		if r, ok := s.Panes[u]; ok && r.Claude != nil {
			st := ""
			if r.Activity != nil {
				st = r.Activity.State
			}
			parts = append(parts, fmt.Sprintf("claude %s [%s] %s", r.Claude.SessionID, st, strings.Join(r.Claude.Args, " ")))
		} else if p, ok := s.Programs[u]; ok && len(p.Job) > 0 {
			parts = append(parts, p.Kind+": "+strings.Join(p.Job[0].Argv, " "))
		}
		if sh, ok := s.Shells[u]; ok {
			parts = append(parts, "cwd "+sh.Cwd)
		}
		return strings.Join(parts, " · ")
	}
	if t := s.Terminal; t != nil {
		for wi, win := range t.Windows {
			name := win.TitleOverride
			fmt.Fprintf(w, "window %d %q\n", wi+1, name)
			for ti, tab := range win.Tabs {
				fmt.Fprintf(w, "  tab %d %q\n", ti+1, tab.TitleOverride)
				for _, l := range tab.Root.Leaves() {
					n := l.NameOverride
					if n == "" {
						n = l.AutoName
					}
					extra := ""
					if l.TmuxSession != "" {
						extra = " → tmux " + l.TmuxSession
					}
					fmt.Fprintf(w, "    pane %q%s %s\n", n, extra, prog(l.PaneUUID))
				}
			}
		}
	}
	for _, m := range s.Mux {
		fmt.Fprintf(w, "tmux %s\n", m.Socket)
		for _, se := range m.Sessions {
			g := ""
			if se.Group != "" {
				g = " group " + se.Group
			}
			fmt.Fprintf(w, "  session %q%s\n", se.Name, g)
			for _, win := range se.Windows {
				flags := ""
				if win.Active {
					flags += "*"
				}
				if win.Zoomed {
					flags += "Z"
				}
				fmt.Fprintf(w, "    %d: %q%s\n", win.Index, win.Name, flags)
				for _, p := range win.Panes {
					fmt.Fprintf(w, "      pane %d %s\n", p.Index, prog(p.PaneUUID))
				}
			}
		}
	}
	return nil
}

func (a *App) cmdStatus() error {
	w := a.Out
	var st DaemonStatus
	if b, err := os.ReadFile(a.L.StatusFile()); err == nil { // #nosec G304
		_ = json.Unmarshal(b, &st)
	}
	lk, err := fs.LockFile(a.L.DaemonLock(), 0)
	running := err != nil
	if lk != nil {
		_ = lk.Unlock()
	}
	if running {
		fmt.Fprintf(w, "daemon: running (pid %d), up %s\n", st.PID, time.Since(st.StartedAt).Round(time.Second))
	} else {
		fmt.Fprintln(w, "daemon: NOT running")
	}
	if svc := a.P.Service(a.Bin, nil); svc != nil {
		s, _ := svc.Status()
		fmt.Fprintf(w, "service: %s\n", s)
	}
	age, id := a.lastSnapshotAge()
	if id == "" {
		fmt.Fprintln(w, "last snapshot: none")
	} else {
		fmt.Fprintf(w, "last snapshot: %s (%s ago)\n", id, age.Round(time.Second))
	}
	if p := fs.ReadPointer(a.L.PendingFile()); p != "" {
		fmt.Fprintf(w, "pending: %s — run `lazarus restore`\n", p)
	} else {
		fmt.Fprintln(w, "pending: none")
	}
	if _, err := os.Stat(a.L.PausedFile()); err == nil {
		fmt.Fprintln(w, "capturing: PAUSED (lazarus resume)")
	}
	panes := a.ReadPaneFiles()
	working, claude := 0, 0
	for _, r := range panes {
		if r.Claude != nil && r.Claude.PID > 0 && a.P.Procs.Alive(r.Claude.PID) {
			claude++
			if r.Activity != nil && r.Activity.State == model.StateWorking {
				working++
			}
		}
	}
	fmt.Fprintf(w, "claude sessions tracked: %d live (%d working)\n", claude, working)
	if un := a.untrackedClaude(panes); len(un) > 0 {
		fmt.Fprintf(w, "claude sessions started before install (restart them once so Lazarus can track them): %d\n", len(un))
		for _, u := range un {
			fmt.Fprintf(w, "  pid %d in %s\n", u.PID, u.Cwd)
		}
	}
	if st.PID > 0 {
		fmt.Fprintf(w, "power: %s · scrollback tick %s · terminal: %s\n", st.Power, st.Tick, st.Terminal)
		up := time.Since(st.StartedAt).Hours()
		fmt.Fprintf(w, "budget: cpu %.2fs total (%.2fs/h) · max rss %.1f MB · %d snapshots · %.1f KB written · %d wakeups (%.1f/h)\n",
			st.CPUUser+st.CPUSys, (st.CPUUser+st.CPUSys)/maxf(up, 0.01), float64(st.RSSKB)/1024, st.Snapshots,
			float64(st.BytesWritten)/1024, st.Wakeups, float64(st.Wakeups)/maxf(up, 0.01))
	}
	if st.LastError != "" {
		fmt.Fprintf(w, "warning: last snapshot failed: %s\n", st.LastError)
	}
	for _, x := range st.Warnings {
		fmt.Fprintf(w, "warning: %s\n", x)
	}
	if b, err := os.ReadFile(a.L.LastRestoreFile()); err == nil { // #nosec G304
		var p restore.Plan
		if json.Unmarshal(b, &p) == nil {
			fmt.Fprintf(w, "last restore: snapshot %s — %s\n", p.SnapshotID, summaryLine(&p))
			for _, x := range p.Warnings {
				fmt.Fprintf(w, "  restore warning: %s\n", x)
			}
		}
	}
	return nil
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

type untracked struct {
	PID int
	Cwd string
}

// untrackedClaude finds interactive claude processes Lazarus can neither see through a pane file
// nor find in Claude Code's registry.
func (a *App) untrackedClaude(panes map[string]model.PaneRecord) []untracked {
	known := map[int]bool{}
	for _, r := range panes {
		if r.Claude != nil {
			known[r.Claude.PID] = true
		}
	}
	t, err := a.P.Procs.Table()
	if err != nil {
		return nil
	}
	var out []untracked
	for _, p := range t {
		if p.Comm != "claude" || known[p.PID] || p.TTY == "" {
			continue
		}
		args, _ := a.P.Procs.Args(p.PID)
		if len(args) > 1 && (args[1] == "bg-pty-host" || args[1] == "mcp") {
			continue
		}
		if c, _ := claudecode.FromRegistry(claudecode.Dir(), p.PID, p.StartedAt, args); c != nil {
			continue // found through Claude Code's own registry: saved and resumable
		}
		cwd, _ := a.P.Procs.Cwd(p.PID)
		out = append(out, untracked{p.PID, cwd})
	}
	return out
}

// cmdRunAll starts every "ready to run" command (and continues held agents) from the last restore.
func (a *App) cmdRunAll(ctx context.Context) error {
	b, err := os.ReadFile(a.L.LastRestoreFile()) // #nosec G304
	if err != nil {
		return fmt.Errorf("no restore recorded yet")
	}
	var p restore.Plan
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	shells := a.ReadShellFiles()
	n := 0
	for _, u := range sortedLaunchUUIDs(&p) {
		var l restore.Launch
		for _, x := range p.Launches {
			if x.PaneUUID == u {
				l = x
			}
		}
		if l.Class != model.ClassReady || l.Program == "" {
			continue
		}
		st, ok := shells[u]
		if !ok || st.TmuxPane == "" {
			fmt.Fprintf(a.Out, "skip %s (not a tmux pane; press Enter in it)\n", l.Where)
			continue
		}
		sock := canon(strings.SplitN(st.Tmux, ",", 2)[0])
		if err := a.Tmux.SendKeys(ctx, sock, st.TmuxPane, "", true); err == nil {
			n++
			fmt.Fprintf(a.Out, "started in %s: %s\n", l.Where, l.Program)
		}
	}
	fmt.Fprintf(a.Out, "%d commands started\n", n)
	return nil
}

// cmdAttachAll opens one terminal window per tmux session (tmux-only mode, §13.2).
func (a *App) cmdAttachAll(ctx context.Context) error {
	servers, _ := a.Tmux.Servers(ctx)
	term := os.Getenv("TERMINAL")
	var launchers [][]string
	if term != "" {
		launchers = append(launchers, []string{term, "-e"})
	}
	launchers = append(launchers, []string{"x-terminal-emulator", "-e"}, []string{"gnome-terminal", "--"},
		[]string{"konsole", "-e"}, []string{"kitty"}, []string{"wezterm", "start", "--"}, []string{"alacritty", "-e"}, []string{"xterm", "-e"})
	var launcher []string
	for _, l := range launchers {
		if _, err := exec.LookPath(l[0]); err == nil {
			launcher = l
			break
		}
	}
	if launcher == nil {
		return fmt.Errorf("no terminal found; set $TERMINAL")
	}
	for _, sock := range servers {
		ms, err := a.Tmux.Snapshot(ctx, sock)
		if err != nil {
			continue
		}
		for _, se := range ms.Sessions {
			if se.Attached {
				continue
			}
			argv := append(append([]string{}, launcher...), "tmux", "-S", sock, "attach", "-t", se.Name)
			cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- terminal launcher
			if err := cmd.Start(); err == nil {
				_ = cmd.Process.Release()
				fmt.Fprintf(a.Out, "opened %s\n", se.Name)
			}
		}
	}
	return nil
}

func (a *App) cmdFiles() error {
	issues := a.FileIssues()
	if len(issues) == 0 {
		fmt.Fprintln(a.Out, "no journaled files look damaged")
		return nil
	}
	for _, f := range issues {
		fmt.Fprintf(a.Out, "%s: %s (last good version %s, %d bytes; %d versions) — lazarus recover %s\n",
			f.Path, f.Reason, f.Good.At.Local().Format(time.RFC822), f.Good.Size, len(f.All), restore.Quote(f.Path))
	}
	return nil
}

func (a *App) cmdRecover(args []string) error {
	fl := flag.NewFlagSet("recover", flag.ContinueOnError)
	ver := fl.Int("version", 0, "version number (1 = oldest); default: last good")
	var file string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		file, args = args[0], args[1:]
	}
	if err := fl.Parse(args); err != nil {
		return err
	}
	if file == "" && fl.NArg() > 0 {
		file = fl.Arg(0)
	}
	if file == "" {
		return fmt.Errorf("usage: lazarus recover <file> [--version N]")
	}
	abs, _ := filepath.Abs(file)
	j := fs.Journal{Dir: a.L.JournalDir()}
	all, err := j.Entries()
	if err != nil {
		return err
	}
	es := all[abs]
	if len(es) == 0 {
		return fmt.Errorf("no journaled versions of %s", abs)
	}
	var pick *fs.JournalEntry
	if *ver > 0 {
		if *ver > len(es) {
			return fmt.Errorf("only %d versions", len(es))
		}
		pick = &es[*ver-1]
	} else {
		for i := len(es) - 1; i >= 0; i-- {
			if es[i].Kind == "good" {
				pick = &es[i]
				break
			}
		}
		if pick == nil {
			pick = &es[len(es)-1]
		}
	}
	data, err := os.ReadFile(j.BlobPath(*pick)) // #nosec G304
	if err != nil {
		return err
	}
	if cur, err := os.ReadFile(abs); err == nil { // #nosec G304
		bk := filepath.Join(a.L.BackupsDir(), "recover", NewSnapshotID(a.Now()), fs.HashBytes([]byte(abs))[:12]+"-"+filepath.Base(abs))
		if err := fs.WriteAtomic(bk, cur); err != nil {
			return fmt.Errorf("backup current file: %w", err)
		}
		fmt.Fprintf(a.Out, "current version backed up to %s\n", bk)
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(abs); err == nil {
		mode = st.Mode().Perm()
	}
	if err := fs.WriteAtomic(abs, data); err != nil {
		return err
	}
	_ = os.Chmod(abs, mode)
	fmt.Fprintf(a.Out, "restored %s from %s version of %s\n", abs, pick.Kind, pick.At.Local().Format(time.RFC822))
	return nil
}

func (a *App) cmdSecret(args []string) error {
	if err := need(args, 2, "secret put|get|del|env <uuid> [NAME]"); err != nil {
		return err
	}
	switch args[0] {
	case "put":
		if err := need(args, 3, "secret put <uuid> <NAME>"); err != nil {
			return err
		}
		return a.SecretPut(args[1], args[2])
	case "get":
		if err := need(args, 3, "secret get <uuid> <NAME>"); err != nil {
			return err
		}
		v, err := a.P.Secrets.Get(secretKey(args[1], args[2]))
		if err != nil {
			return err
		}
		fmt.Fprintln(a.Out, v)
	case "del":
		if err := need(args, 3, "secret del <uuid> <NAME>"); err != nil {
			return err
		}
		return a.P.Secrets.Delete(secretKey(args[1], args[2]))
	case "env":
		fmt.Fprint(a.Out, a.SecretEnv(args[1]))
	case "prune":
		a.deleteSecrets(args[1:])
	default:
		return fmt.Errorf("unknown secret command %q", args[0])
	}
	return nil
}

// cmdOfferRestore asks at the first shell after boot in tmux-only mode (§13.2).
func (a *App) cmdOfferRestore(ctx context.Context) error {
	if a.UpdatePendingPointer() == "" {
		return nil
	}
	lk, err := fs.LockFile(filepath.Join(a.L.StateDir, "offer.lock"), 0)
	if err != nil {
		return nil // another shell is already asking
	}
	defer func() { _ = lk.Unlock() }()
	if !a.Cfg.TmuxOnlyAutorestore {
		fmt.Fprint(a.Out, "Lazarus: restore previous session? [Y/n] ")
		var ans string
		_, _ = fmt.Scanln(&ans)
		if ans = strings.ToLower(strings.TrimSpace(ans)); ans == "n" || ans == "no" {
			fmt.Fprintln(a.Out, "skipped — run `lazarus restore` any time")
			return nil
		}
	}
	p, err := a.Restore(ctx, RestoreOpts{})
	if err != nil {
		return err
	}
	fmt.Fprintln(a.Out, "Lazarus:", summaryLine(p))
	// attach this window to the last active session
	for _, m := range p.Mux {
		if ms, err := a.Tmux.Snapshot(ctx, m.Socket); err == nil && ms.LastSession != "" {
			fmt.Fprintf(a.Out, "attach: tmux -S %s attach -t %s   (lazarus attach-all opens the rest)\n", m.Socket, shellstate.AnsiQuote(ms.LastSession))
		}
	}
	return nil
}
