package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

type check struct {
	ok   bool
	warn bool
	name string
	fix  string
}

func (a *App) cmdDoctor(ctx context.Context, _ []string) error {
	var cs []check
	add := func(ok bool, name, fix string) { cs = append(cs, check{ok: ok, name: name, fix: fix}) }
	warn := func(name, fix string) { cs = append(cs, check{ok: true, warn: true, name: name, fix: fix}) }

	if _, err := LoadConfig(a.L.ConfigFile()); err != nil {
		add(false, "config", err.Error())
	} else {
		add(true, "config "+a.L.ConfigFile(), "")
	}
	add(!strings.ContainsAny(a.Bin, " '\""), "binary "+a.Bin, "install it at a path without spaces")
	// service + daemon
	svc, _ := a.P.Service(a.Bin, nil).Status()
	add(strings.HasPrefix(svc, "running"), "background service: "+svc, "run `lazarus install`")
	lk, err := fs.LockFile(a.L.DaemonLock(), 0)
	add(err != nil, "daemon holds its lock", "the daemon isn't running; check "+a.L.LogFile())
	if lk != nil {
		_ = lk.Unlock()
	}
	// Claude hooks
	h := home()
	settings, _ := os.ReadFile(filepath.Join(h, ".claude", "settings.json")) // #nosec G304
	have := 0
	for _, e := range a.supportedClaudeEvents() {
		if bytes.Contains(settings, []byte(jsonEsc(shellQuoteSingle(a.Bin)+hookMarker+e))) {
			have++
		}
	}
	add(have == len(a.supportedClaudeEvents()), fmt.Sprintf("Claude Code hooks (%d/%d events, claude %s)", have, len(a.supportedClaudeEvents()), claudeVersion()),
		"run `lazarus install`")
	if un := a.untrackedClaude(a.ReadPaneFiles()); len(un) > 0 {
		warn(fmt.Sprintf("%d claude sessions were started before install and aren't tracked", len(un)), "restart each one once (exit, then `claude --resume <id>`)")
	}
	// tmux
	tc, _ := os.ReadFile(filepath.Join(h, ".tmux.conf")) // #nosec G304
	add(bytes.Contains(tc, []byte(a.L.TmuxConf())), "tmux hooks line in ~/.tmux.conf", "run `lazarus install`")
	if out, err := exec.Command("tmux", "-V").Output(); err == nil {
		add(true, strings.TrimSpace(string(out)), "")
	} else {
		warn("tmux not found", "install tmux for tmux restore")
	}
	if resurrectAutoRestore(tc) {
		warn("tmux-continuum auto-restore is on (double restore)", "set -g @continuum-restore 'off'")
	}
	// shell
	zrc, _ := os.ReadFile(filepath.Join(h, ".zshrc")) // #nosec G304
	add(bytes.Contains(zrc, []byte("shell-init zsh")), "shell line in ~/.zshrc", "run `lazarus install`")
	if os.Getenv("LAZARUS_PANE_UUID") != "" {
		add(true, "this shell has a pane identity", "")
	} else {
		warn("this shell started before install (no pane identity)", "open a new tab")
	}
	// secrets
	key := "lazarus/doctor/TEST"
	perr := a.P.Secrets.Put(key, "ok")
	v, gerr := a.P.Secrets.Get(key)
	_ = a.P.Secrets.Delete(key)
	add(perr == nil && gerr == nil && v == "ok", "secret store (Keychain / Secret Service) round trip", fmt.Sprint(perr, gerr))
	// terminal
	t, _, sock := a.newTerminal()
	switch {
	case t == nil:
		warn("no terminal API: tmux-only mode (layout is carried by tmux)", "use iTerm2 (macOS) or kitty/WezTerm (Linux) for window/tab restore")
	default:
		if _, err := os.Stat(sock); err != nil && runtime.GOOS == "darwin" {
			add(false, "iTerm2 API socket "+sock, "iTerm2 → Settings → General → Magic → Enable Python API, then restart iTerm2")
			break
		}
		tctx, cancel := context.WithTimeout(ctx, 70*time.Second)
		fmt.Fprintln(a.Out, "… connecting to "+t.Name()+" (approve any prompt that appears)")
		ok := t.Available(tctx)
		var serr error
		if ok {
			_, serr = t.Snapshot(tctx)
		}
		cancel()
		add(ok && serr == nil, t.Name()+" API connection and snapshot", fmt.Sprintf("allow Lazarus in the prompt (%v)", serr))
	}
	if runtime.GOOS == "darwin" {
		if b, err := exec.Command("defaults", "read", "com.googlecode.iterm2", "NSQuitAlwaysKeepsWindows").Output(); err == nil && strings.TrimSpace(string(b)) == "1" {
			warn("iTerm2 restores its own windows on launch (double restore)", "defaults write com.googlecode.iterm2 NSQuitAlwaysKeepsWindows -bool false (ask Lazarus to do it during install)")
		}
	}
	// notifications
	if err := a.P.Notify.Notify("Lazarus doctor", "Notifications work."); err != nil {
		warn("notifications failed: "+err.Error(), "allow notifications for Script Editor/osascript")
	}
	// Layer 0
	if a.P.SleepConfig != nil {
		if sc, err := a.P.SleepConfig(); err == nil {
			warn(layer0Summary(sc), "")
		}
	}
	// snapshot + test restore plan
	if age, id := a.lastSnapshotAge(); id != "" {
		add(age < 15*time.Minute, fmt.Sprintf("last snapshot %s ago", age.Round(time.Second)), "is the daemon running?")
		if _, p, _, err := a.PlanRestore(ctx, RestoreOpts{From: id, DryRun: true}); err == nil {
			add(true, fmt.Sprintf("test restore plan of %s: %s", id, summaryLine(p)), "")
		} else {
			add(false, "test restore plan", err.Error())
		}
	} else {
		warn("no snapshot yet", "it appears within a few seconds of the daemon starting")
	}
	if p := fs.ReadPointer(a.L.PendingFile()); p != "" {
		warn("pending snapshot "+p+" not restored", "run `lazarus restore`")
	}
	fail := 0
	for _, c := range cs {
		mark := "✓"
		switch {
		case !c.ok:
			mark, fail = "✗", fail+1
		case c.warn:
			mark = "!"
		}
		fmt.Fprintf(a.Out, "%s %s\n", mark, c.name)
		if (!c.ok || c.warn) && c.fix != "" {
			fmt.Fprintf(a.Out, "    → %s\n", c.fix)
		}
	}
	if fail > 0 {
		return exitCode(1)
	}
	return nil
}

func layer0Summary(sc map[string]string) string {
	if s := sc["summary"]; s != "" { // Linux
		return "Layer 0 (sleep before empty): " + s
	}
	return fmt.Sprintf("Layer 0 (sleep before empty): hibernatemode=%s standby=%s — %s", sc["hibernatemode"], sc["standby"],
		map[bool]string{true: "asleep, macOS hibernates at the end of the battery (seen on this Mac); awake, Lazarus sleeps the Mac at sleep_at_percent",
			false: "see DECISIONS.md"}[runtime.GOARCH == "arm64"])
}

var _ = restore.Quote
