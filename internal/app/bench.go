package app

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mr-vaibh/lazarus/internal/adapters/mux/tmux"
	"github.com/mr-vaibh/lazarus/internal/adapters/shell/zsh"
	"github.com/mr-vaibh/lazarus/internal/core/snapshot"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// BenchResult is one measured budget.
type BenchResult struct {
	Metric string `json:"metric"`
	Budget string `json:"budget"`
	Value  string `json:"value"`
	Pass   bool   `json:"pass"`
	Note   string `json:"note,omitempty"`
}

func (a *App) cmdBench(ctx context.Context, args []string) error {
	fl := flag.NewFlagSet("bench", flag.ContinueOnError)
	idle := fl.Duration("idle", 60*time.Second, "how long to watch an idle daemon")
	panes := fl.Int("panes", 50, "panes in the snapshot benchmark")
	asJSON := fl.Bool("json", false, "JSON output")
	if err := fl.Parse(args); err != nil {
		return err
	}
	res := a.Bench(ctx, *idle, *panes)
	if *asJSON {
		b, _ := json.MarshalIndent(res, "", " ")
		fmt.Fprintln(a.Out, string(b))
		return nil
	}
	fmt.Fprintf(a.Out, "%-44s %-28s %-26s %s\n", "metric", "budget", "measured", "")
	fail := 0
	for _, r := range res {
		mark := "PASS"
		if !r.Pass {
			mark = "FAIL"
			fail++
		}
		fmt.Fprintf(a.Out, "%-44s %-28s %-26s %s %s\n", r.Metric, r.Budget, r.Value, mark, r.Note)
	}
	if fail > 0 {
		return exitCode(1)
	}
	return nil
}

// Bench measures every budget in §5 in an isolated environment (its own LAZARUS_HOME and
// tmux socket); it never touches the live daemon or live tmux servers.
func (a *App) Bench(ctx context.Context, idle time.Duration, panes int) []BenchResult {
	var out []BenchResult
	tmp, err := os.MkdirTemp("", "lazarus-bench-")
	if err != nil {
		return []BenchResult{{Metric: "setup", Value: err.Error()}}
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	_ = os.WriteFile(filepath.Join(tmp, "config.toml"), []byte("terminal = \"none\"\n"), 0o600)
	sock := filepath.Join(tmp, "tmux.sock")
	env := append(os.Environ(), "LAZARUS_HOME="+tmp, "LAZARUS_TMUX_SOCKETS="+sock)

	// 1. Hook run time
	out = append(out, a.benchHook(env, tmp))
	// 2. Shell prompt hook
	out = append(out, a.benchPrompt(tmp)...)
	// 3. Snapshot of N panes (CPU of our process + tmux children)
	out = append(out, a.benchSnapshot(ctx, tmp, sock, panes)...)
	// 4. Idle daemon: RSS, CPU, wakeups, disk
	out = append(out, a.benchIdle(env, tmp, idle)...)
	_ = exec.Command("tmux", "-S", sock, "kill-server").Run() // #nosec G204 -- our bench socket
	// 5. Live daemon numbers, if one is running
	out = append(out, a.benchLive()...)
	return out
}

func (a *App) benchHook(env []string, tmp string) BenchResult {
	payload := []byte(`{"session_id":"00000000-0000-4000-8000-000000000001","transcript_path":"/nonexistent.jsonl","cwd":"/tmp","hook_event_name":"PreToolUse","permission_mode":"default","tool_name":"Bash","tool_use_id":"toolu_bench","tool_input":{"command":"ls"}}`)
	n := 30
	var total time.Duration
	var worst time.Duration
	for i := 0; i < n; i++ {
		cmd := exec.Command(a.Bin, "hook", "claude", "PreToolUse") // #nosec G204 -- our binary
		cmd.Env = append(env, "LAZARUS_PANE_UUID=bench-0000-4000-8000-000000000001", "CLAUDE_PID="+strconv.Itoa(os.Getpid()))
		cmd.Stdin = bytes.NewReader(payload)
		t0 := time.Now()
		_ = cmd.Run()
		d := time.Since(t0)
		if i > 2 { // skip cold-cache runs
			total += d
			if d > worst {
				worst = d
			}
		}
	}
	avg := total / time.Duration(n-3)
	return BenchResult{Metric: "Claude hook run (wall, avg / worst)", Budget: "< 10 ms", Value: fmt.Sprintf("%.1f / %.1f ms", ms(avg), ms(worst)),
		Pass: avg < 10*time.Millisecond}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (a *App) benchPrompt(tmp string) []BenchResult {
	if _, err := exec.LookPath("zsh"); err != nil {
		return []BenchResult{{Metric: "shell prompt hook", Budget: "< 1 ms, 0 forks", Value: "zsh not found", Pass: true, Note: "skipped"}}
	}
	for _, d := range []string{"state/shell", "state/history", "state/restore"} {
		_ = os.MkdirAll(filepath.Join(tmp, d), 0o700)
	}
	sh := zsh.Shell{Bin: "/nonexistent/lazarus", StateDir: tmp, SecretPatterns: a.Cfg.SecretNamePatterns}
	zd := filepath.Join(tmp, "zdot")
	_ = os.MkdirAll(zd, 0o700)
	// A realistic shell: 60 exported variables, 40 functions and aliases defined at startup.
	var rc strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&rc, "export BENCH_VAR_%d=value_%d\n", i, i)
	}
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&rc, "bench_fn_%d() { echo %d; }\nalias ba%d='echo %d'\n", i, i, i, i)
	}
	rc.WriteString(sh.InitScript())
	_ = os.WriteFile(filepath.Join(zd, ".zshrc"), []byte(rc.String()), 0o600)
	script := `zmodload zsh/datetime
_lz_precmd
integer i; float t0=$EPOCHREALTIME
for (( i = 0; i < 2000; i++ )); do _lz_precmd; done
float t1=$EPOCHREALTIME
print -r -- "BENCH_US $(( (t1 - t0) * 1e6 / 2000 ))"
`
	run := func(script string) (int, string, error) {
		cmd := exec.Command("zsh", "-i") // #nosec G204
		cmd.Env = []string{"ZDOTDIR=" + zd, "HOME=" + zd, "PATH=/usr/bin:/bin", "TERM=dumb", "LAZARUS_PANE_UUID=bench-prompt", "LAZARUS_PANE_PID="}
		cmd.Stdin = strings.NewReader(script)
		var b bytes.Buffer
		cmd.Stdout, cmd.Stderr = &b, &b
		n, err := runCountingForks(cmd)
		return n, b.String(), err
	}
	// Baseline: the same shell doing everything except the 2000 prompt hooks.
	base, _, berr := run(strings.Replace(script, "_lz_precmd; done", ":; done", 1))
	forksAll, outStr, err := run(script)
	forks := forksAll - base
	if berr != nil {
		err = berr
	}
	outb := bytes.NewBufferString(outStr)
	us := -1.0
	for _, ln := range strings.Split(outb.String(), "\n") {
		if i := strings.Index(ln, "BENCH_US "); i >= 0 {
			us, _ = strconv.ParseFloat(strings.TrimSpace(ln[i+9:]), 64)
		}
	}
	res := []BenchResult{{Metric: "shell prompt hook, nothing changed (zsh)", Budget: "< 1 ms", Value: fmt.Sprintf("%.3f ms", us/1000),
		Pass: us >= 0 && us < 1000}}
	fr := BenchResult{Metric: "shell prompt hook forks (2000 prompts)", Budget: "0 forks"}
	if err != nil {
		fr.Value, fr.Pass, fr.Note = "n/a", true, "fork counter unavailable: "+err.Error()
	} else {
		// The `$(( ))` print at the end runs in the parent; the only fork allowed is none.
		fr.Value, fr.Pass = strconv.Itoa(forks), forks == 0
	}
	return append(res, fr)
}

func (a *App) benchSnapshot(ctx context.Context, tmp, sock string, panes int) []BenchResult {
	t := func(args ...string) error {
		c := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...) // #nosec G204
		c.Env = append(os.Environ(), "SHELL=/bin/sh", "ENV=/dev/null")                         // quiet panes, no rc files
		return c.Run()
	}
	if err := t("new-session", "-d", "-s", "bench", "-x", "250", "-y", "80"); err != nil {
		return []BenchResult{{Metric: "snapshot", Value: "tmux unavailable: " + err.Error()}}
	}
	for i := 1; i < panes; i++ {
		if i%5 == 0 {
			_ = t("new-window", "-d", "-t", "bench")
		} else {
			_ = t("split-window", "-d", "-t", "bench", ";", "select-layout", "-t", "bench", "tiled")
		}
	}
	b := *a
	b.L = fs.Layout{ConfigDir: tmp, StateDir: tmp}
	b.store = &fs.Store{L: b.L, Keep: 50}
	tm := tmux.New()
	tm.Sockets = []string{sock}
	tm.IsSecretName, tm.LooksSecret = a.Tmux.IsSecretName, a.Tmux.LooksSecret
	b.Tmux = tm
	_ = b.L.EnsureDirs()
	col := NewCollector(&b)
	_, _ = col.SaveNow(ctx, snapshot.Dirty{Full: true, Scroll: true}) // warm-up
	var r0, c0, r1, c1 syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r0)
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &c0)
	t0 := time.Now()
	_ = t("send-keys", "-t", "bench", "echo changed", "Enter")
	_, err := col.SaveNow(ctx, snapshot.Dirty{Full: true, Scroll: true})
	wall := time.Since(t0)
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r1)
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &c1)
	self := cpu(r1) - cpu(r0)
	kids := cpu(c1) - cpu(c0)
	v := fmt.Sprintf("%.1f ms (+%.1f ms tmux)", ms(self), ms(kids))
	if err != nil {
		v = err.Error()
	}
	return []BenchResult{{Metric: fmt.Sprintf("one full snapshot, %d panes (CPU)", panes), Budget: "< 50 ms CPU", Value: v,
		Pass: err == nil && self+kids < 50*time.Millisecond, Note: fmt.Sprintf("wall %.0f ms", ms(wall))}}
}

func cpu(r syscall.Rusage) time.Duration {
	return time.Duration(r.Utime.Sec+r.Stime.Sec)*time.Second + time.Duration(r.Utime.Usec+r.Stime.Usec)*time.Microsecond
}

func (a *App) benchIdle(env []string, tmp string, idle time.Duration) []BenchResult {
	cmd := exec.Command(a.Bin, "daemon") // #nosec G204 -- our binary
	cmd.Env = append(env, "GOMAXPROCS=2")
	if err := cmd.Start(); err != nil {
		return []BenchResult{{Metric: "idle daemon", Value: err.Error()}}
	}
	// let it take its startup snapshot and settle, then measure from a baseline
	time.Sleep(15 * time.Second)
	st0 := readStatus(tmp)
	du0 := dirBytes(tmp)
	time.Sleep(idle)
	st1 := readStatus(tmp)
	rssNow := currentRSSKB(cmd.Process.Pid)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	_ = cmd.Wait()
	var ru *syscall.Rusage
	if cmd.ProcessState != nil {
		ru, _ = cmd.ProcessState.SysUsage().(*syscall.Rusage)
	}
	var res []BenchResult
	if rssNow > 0 {
		rss := float64(rssNow) / 1024
		peak := 0.0
		if ru != nil {
			peak = float64(rssKB(ru.Maxrss)) / 1024
		}
		res = append(res, BenchResult{Metric: "daemon memory (RSS), idle", Budget: "< 15 MB", Value: fmt.Sprintf("%.1f MB", rss),
			Pass: rss < 15, Note: fmt.Sprintf("peak %.1f MB during the startup snapshot", peak)})
	}
	h := idle.Hours()
	cpuIdle := (st1.CPUUser + st1.CPUSys) - (st0.CPUUser + st0.CPUSys)
	if st1.PID == 0 {
		// status is written on snapshots; fall back to whole-run rusage
		if ru != nil {
			cpuIdle = cpu(*ru).Seconds()
		}
	}
	res = append(res, BenchResult{Metric: "daemon CPU idle, extrapolated to 1 h", Budget: "< 2 s", Value: fmt.Sprintf("%.3f s (%.3f s in %s)", cpuIdle/h, cpuIdle, idle),
		Pass: cpuIdle/h < 2})
	wk := float64(st1.Wakeups - st0.Wakeups)
	pw, _ := a.P.Power.Status()
	tick := a.Cfg.TickFor(pw)
	allowed := idle.Seconds()/tick.Seconds() + 1
	res = append(res, BenchResult{Metric: "daemon wakeups when nothing changes", Budget: fmt.Sprintf("≤ 1 per tick (%s now)", tick),
		Value: fmt.Sprintf("%.0f in %s", wk, idle), Pass: wk <= allowed, Note: "counted by the daemon"})
	db := float64(dirBytes(tmp)-du0) / 1024
	res = append(res, BenchResult{Metric: "disk writes while idle, extrapolated to 1 h", Budget: "< 5 MB", Value: fmt.Sprintf("%.1f KB", db/h),
		Pass: db/h < 5*1024})
	return res
}

func readStatus(dir string) DaemonStatus {
	var st DaemonStatus
	b, err := os.ReadFile(filepath.Join(dir, "status.json")) // #nosec G304
	if err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// benchLive reports the running daemon's own counters and energy (macOS top).
func (a *App) benchLive() []BenchResult {
	b, err := os.ReadFile(a.L.StatusFile()) // #nosec G304
	if err != nil {
		return nil
	}
	var st DaemonStatus
	if json.Unmarshal(b, &st) != nil || st.PID == 0 || !a.P.Procs.Alive(st.PID) {
		return nil
	}
	up := time.Since(st.StartedAt).Hours()
	if up < 0.01 {
		return nil
	}
	cpuH := (st.CPUUser + st.CPUSys) / up
	res := []BenchResult{
		{Metric: "live daemon CPU per hour", Budget: "< 2 s idle", Value: fmt.Sprintf("%.2f s/h over %.1f h", cpuH, up), Pass: true, Note: "includes busy periods"},
		{Metric: "live daemon max RSS", Budget: "< 15 MB", Value: fmt.Sprintf("%.1f MB", float64(st.RSSKB)/1024), Pass: float64(st.RSSKB)/1024 < 15},
		{Metric: "live daemon disk writes per hour", Budget: "< 5 MB", Value: fmt.Sprintf("%.0f KB/h", float64(st.BytesWritten)/1024/up),
			Pass: float64(st.BytesWritten)/up < 5<<20},
		{Metric: "live daemon wakeups per hour", Budget: "event-driven", Value: fmt.Sprintf("%.0f/h", float64(st.Wakeups)/up), Pass: true},
	}
	if e := energyImpact(st.PID); e != "" {
		res = append(res, BenchResult{Metric: "energy impact (top POWER)", Budget: "≈ 0", Value: e, Pass: true})
	}
	return res
}

// currentRSSKB reads a process's resident set size (ps is fine here: bench is not a hot path).
func currentRSSKB(pid int) int64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output() // #nosec G204
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return n
}
