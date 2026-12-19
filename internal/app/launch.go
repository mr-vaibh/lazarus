package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/shell/shellstate"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

func (a *App) readSession() (*RestoreSession, error) {
	b, err := os.ReadFile(filepath.Join(a.L.RestoreDir(), "session.json")) // #nosec G304
	if err != nil {
		return nil, err
	}
	var s RestoreSession
	return &s, json.Unmarshal(b, &s)
}

// held reports whether `lazarus hold` was run for this restore.
func (a *App) held(s *RestoreSession) bool {
	st, err := os.Stat(a.L.HoldFile())
	return err == nil && (s == nil || !st.ModTime().Before(s.StartedAt.Add(-time.Second)))
}

func sleepUntil(t time.Time) {
	if d := time.Until(t); d > 0 {
		time.Sleep(d)
	}
}

// Gate waits for the grace period; exit status 0 = go ahead, 1 = held (§11.D).
func (a *App) Gate(_ string) int {
	s, err := a.readSession()
	if err != nil {
		return 0
	}
	sleepUntil(s.GraceUntil)
	if a.held(s) {
		return 1
	}
	return 0
}

// LaunchCmd prints the shell code that starts a pane's Claude session (eval'd by the shell).
func (a *App) LaunchCmd(uuid string) (string, error) {
	p := filepath.Join(a.L.RestoreDir(), uuid+".launch.json")
	b, err := os.ReadFile(p) // #nosec G304
	if err != nil {
		return "", fmt.Errorf("no launch for pane %s: %w", uuid, err)
	}
	var l restore.Launch
	if err := json.Unmarshal(b, &l); err != nil || l.Agent == nil {
		return "", fmt.Errorf("bad launch file: %v", err)
	}
	al := l.Agent
	sess, _ := a.readSession()
	start := time.Now()
	if sess != nil {
		start = sess.StartedAt
	}
	sleepUntil(start.Add(time.Duration(al.StartAt * float64(time.Second))))
	briefing := ""
	if al.Continue {
		if sess != nil {
			// continued agents keep their batch spacing after the grace period
			sleepUntil(sess.GraceUntil.Add(time.Duration(al.StartAt * float64(time.Second))))
		}
		if al.Transcript {
			waitNetwork(time.Duration(a.Cfg.NetworkWaitS) * time.Second)
		}
		if a.held(sess) {
			fmt.Fprintln(a.Err, "lazarus: hold is on — resuming without continuing")
		} else {
			snapID := ""
			var crash time.Time
			if sess != nil {
				snapID, crash = sess.SnapshotID, sess.CrashTime
			}
			d := policy.DecideContinue(a.continueRecords(), snapID, al.SessionID, crash, time.Now(), 0)
			if d == policy.ContinueYes {
				// Recorded before the briefing is sent, so a crash right now can't cause a second continue.
				if err := a.addContinueRecord(policy.ContinueRecord{SnapshotID: snapID, SessionID: al.SessionID, ContinuedAt: time.Now()}); err == nil {
					briefing = al.Briefing
				}
			}
		}
	}
	if !al.Continue && al.Transcript {
		waitNetwork(time.Duration(a.Cfg.NetworkWaitS) * time.Second)
	}
	if a.claudeRunning(al.SessionID) {
		return "printf '%s\\n' " + shellstate.AnsiQuote("Lazarus: claude session "+al.SessionID+" is already running elsewhere; not starting it again."), nil
	}
	if al.UnsentInput != "" && briefing == "" && os.Getenv("TMUX_PANE") != "" {
		cmd := exec.Command(a.Bin, "typeback", uuid, al.SessionID) // #nosec G204 -- our binary
		cmd.Env = append(os.Environ(), "LAZARUS_TYPEBACK="+al.UnsentInput)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err == nil {
			_ = cmd.Process.Release()
		}
	}
	_ = os.Remove(p) // consumed only now: an interrupted wait can be retried
	argv := restore.ResumeArgv(a.Agent, al, briefing)
	run := restore.QuoteArgs(argv)
	// Retries never resend the briefing (it may already have been delivered: once per crash).
	retry := restore.QuoteArgs(restore.ResumeArgv(a.Agent, al, ""))
	if al.Stdout != "" {
		run += " >> " + restore.Quote(al.Stdout) + " 2>&1"
		retry += " >> " + restore.Quote(al.Stdout) + " 2>&1"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "builtin cd -- %s 2>/dev/null\n", shellstate.AnsiQuote(al.Cwd))
	if !al.Transcript {
		sb.WriteString("printf '\\033[1;33m%s\\033[0m\\n' " + shellstate.AnsiQuote("Lazarus: transcript for "+al.SessionID+" is missing; starting a new claude here.") + "\n")
	}
	// Retry a claude that exits with an error within 10 s, twice, with a growing delay (§10.3).
	fmt.Fprintf(&sb, "_lz_try=0; while :; do _lz_t0=$SECONDS; if [ $_lz_try -eq 0 ]; then %s; else %s; fi; _lz_rc=$?; "+
		"if [ $_lz_rc -eq 0 ] || [ $((SECONDS - _lz_t0)) -gt 10 ] || [ $_lz_try -ge 2 ]; then break; fi; "+
		"_lz_try=$((_lz_try + 1)); printf 'Lazarus: claude exited (%%s); retrying in %%ss\\n' $_lz_rc $((_lz_try * 5)); sleep $((_lz_try * 5)); "+
		"done; [ $_lz_rc -ne 0 ] && [ $_lz_try -ge 2 ] && printf 'Lazarus: claude keeps failing; check your network and run it again with ↑\\n'; "+
		"unset _lz_try _lz_t0 _lz_rc\n", run, retry)
	return sb.String(), nil
}

func waitNetwork(max time.Duration) {
	deadline := time.Now().Add(max)
	for {
		if networkUp() || time.Now().After(deadline) {
			return
		}
		time.Sleep(time.Second)
	}
}

// networkUp reports whether any non-loopback interface is up with an address (no traffic sent).
func networkUp() bool {
	ifs, err := net.Interfaces()
	if err != nil {
		return true
	}
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, ad := range addrs {
			if ip, ok := ad.(*net.IPNet); ok && ip.IP.IsGlobalUnicast() {
				return true
			}
		}
	}
	return false
}

// claudeRunning reports whether a claude process for this session id is alive.
func (a *App) claudeRunning(sessionID string) bool {
	for _, r := range a.ReadPaneFiles() {
		if r.Claude != nil && r.Claude.SessionID == sessionID && r.Claude.PID > 0 && a.P.Procs.Alive(r.Claude.PID) {
			if st, err := a.P.Procs.StartTime(r.Claude.PID); err == nil && !st.After(r.Claude.StartedAt.Add(time.Minute)) {
				return true
			}
		}
	}
	return false
}

// TypeBack types unsent input into the pane's Claude once it is running (tmux panes).
func (a *App) TypeBack(uuid, sessionID string) error {
	text := os.Getenv("LAZARUS_TYPEBACK")
	pane := os.Getenv("TMUX_PANE")
	sock := strings.SplitN(os.Getenv("TMUX"), ",", 2)[0]
	if text == "" || pane == "" || sock == "" {
		return nil
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		out, err := a.Tmux.Capture(context.Background(), sock, pane, 30)
		if err != nil {
			return err
		}
		if strings.Contains(out, "? for shortcuts") || boxInput.MatchString(lastNonEmpty(out)) || strings.Contains(out, "│ >") {
			return a.Tmux.SendKeys(context.Background(), sock, pane, text, false)
		}
	}
	return errors.New("claude input prompt never appeared; unsent input not typed back")
}

func lastNonEmpty(s string) string {
	ls := strings.Split(strings.TrimRight(s, "\n "), "\n")
	return ls[len(ls)-1]
}

// PaneExec replaces this process with the user's login shell carrying the pane's identity.
func (a *App) PaneExec(uuid string) error {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	if st, ok := a.ReadShellFiles()[uuid]; ok && st.Cwd != "" {
		_ = os.Chdir(st.Cwd)
	}
	env := os.Environ()
	out := env[:0]
	for _, e := range env {
		if strings.HasPrefix(e, "LAZARUS_PANE_UUID=") || strings.HasPrefix(e, "LAZARUS_RESTORE=") || strings.HasPrefix(e, "LAZARUS_PANE_TTY=") {
			continue
		}
		out = append(out, e)
	}
	out = append(out, "LAZARUS_PANE_UUID="+uuid, "LAZARUS_RESTORE="+uuid)
	return syscall.Exec(shell, []string{"-" + filepath.Base(shell)}, out) // #nosec G204 -- user's own shell
}

// secretKey is the secret-store key for a pane variable.
func secretKey(uuid, name string) string { return "lazarus/" + uuid + "/" + name }

// SecretPut stores LAZARUS_SECRET_VALUE.
func (a *App) SecretPut(uuid, name string) error {
	if !shellstate.ValidName(name, false) {
		return fmt.Errorf("bad variable name")
	}
	return a.P.Secrets.Put(secretKey(uuid, name), os.Getenv("LAZARUS_SECRET_VALUE"))
}

// SecretEnv prints export lines for a pane's secret variables (consumed by eval; never written to disk).
func (a *App) SecretEnv(uuid string) string {
	st, ok := a.ReadShellFiles()[uuid]
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, n := range st.SecretVars {
		if !shellstate.ValidName(n, false) {
			continue
		}
		v, err := a.P.Secrets.Get(secretKey(uuid, n))
		if err != nil {
			continue
		}
		sb.WriteString("export " + n + "=" + shellstate.AnsiQuote(v) + "\n")
	}
	return sb.String()
}

// writeHold creates the hold flag.
func (a *App) writeHold() error {
	return fs.WriteAtomic(a.L.HoldFile(), []byte(time.Now().Format(time.RFC3339)+"\n"))
}
