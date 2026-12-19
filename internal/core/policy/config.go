// Package policy holds configuration, budgets, tick intervals and the pending/once-per-crash rules.
package policy

import (
	"fmt"
	"strings"
	"time"
)

// Ticks are scrollback tick intervals in seconds (§7.5).
type Ticks struct {
	AC          int `toml:"ac"`
	BatteryHigh int `toml:"battery_high"`
	BatteryMid  int `toml:"battery_mid"`
	BatteryLow  int `toml:"battery_low"`
}

// Config is config.toml (§15). Every key is optional.
type Config struct {
	Terminal             string   `toml:"terminal"`
	RestoreOnCleanQuit   string   `toml:"restore_on_clean_quit"`
	TmuxOnlyAutorestore  bool     `toml:"tmux_only_autorestore"`
	ClaudeLaunchBatch    int      `toml:"claude_launch_batch"`
	ClaudeLaunchGapS     float64  `toml:"claude_launch_gap_s"`
	NetworkWaitS         int      `toml:"network_wait_s"`
	AutoContinue         bool     `toml:"auto_continue"`
	AutoContinueGraceS   int      `toml:"auto_continue_grace_s"`
	AutoContinueMaxAgeH  int      `toml:"auto_continue_max_age_h"`
	AutoRestartMode      string   `toml:"auto_restart_mode"`
	AutoRestart          []string `toml:"auto_restart"`
	NeverAuto            []string `toml:"never_auto"`
	RestoreUnsentInput   bool     `toml:"restore_unsent_input"`
	SecretNamePatterns   []string `toml:"secret_name_patterns"`
	KeepSnapshots        int      `toml:"keep_snapshots"`
	ScrollbackLines      int      `toml:"scrollback_lines"`
	JournalMaxAgeH       int      `toml:"journal_max_age_h"`
	JournalMaxMB         int      `toml:"journal_max_mb"`
	JournalMaxFileMB     int      `toml:"journal_max_file_mb"`
	ClosedPaneRetentionD int      `toml:"closed_pane_retention_d"`
	SleepAtPercent       int      `toml:"sleep_at_percent"`
	EditorRestore        bool     `toml:"editor_restore"`
	Ticks                Ticks    `toml:"ticks"`
}

// Defaults returns the built-in configuration.
func Defaults() Config {
	return Config{
		Terminal: "auto", RestoreOnCleanQuit: "ask", ClaudeLaunchBatch: 4, ClaudeLaunchGapS: 1.5,
		NetworkWaitS: 60, AutoContinue: true, AutoContinueGraceS: 20, AutoContinueMaxAgeH: 24,
		AutoRestartMode: "safe", RestoreUnsentInput: true,
		SecretNamePatterns: []string{"*KEY*", "*TOKEN*", "*SECRET*", "*PASSWORD*", "*CREDENTIAL*"},
		KeepSnapshots:      50, ScrollbackLines: 2000, JournalMaxAgeH: 48, JournalMaxMB: 1024, JournalMaxFileMB: 50,
		ClosedPaneRetentionD: 7, SleepAtPercent: 3,
		Ticks: Ticks{AC: 600, BatteryHigh: 120, BatteryMid: 30, BatteryLow: 15},
	}
}

// Validate checks values and returns a clear error for the first problem.
func (c Config) Validate() error {
	oneOf := func(key, v string, allowed ...string) error {
		for _, a := range allowed {
			if v == a {
				return nil
			}
		}
		return fmt.Errorf("config: %s = %q, must be one of %s", key, v, strings.Join(allowed, ", "))
	}
	if err := oneOf("terminal", c.Terminal, "auto", "iterm2", "kitty", "wezterm", "none"); err != nil {
		return err
	}
	if err := oneOf("restore_on_clean_quit", c.RestoreOnCleanQuit, "always", "ask", "never"); err != nil {
		return err
	}
	if err := oneOf("auto_restart_mode", c.AutoRestartMode, "safe", "all"); err != nil {
		return err
	}
	pos := map[string]float64{
		"claude_launch_batch": float64(c.ClaudeLaunchBatch), "keep_snapshots": float64(c.KeepSnapshots),
		"scrollback_lines": float64(c.ScrollbackLines), "ticks.ac": float64(c.Ticks.AC),
		"ticks.battery_high": float64(c.Ticks.BatteryHigh), "ticks.battery_mid": float64(c.Ticks.BatteryMid),
		"ticks.battery_low": float64(c.Ticks.BatteryLow),
	}
	for k, v := range pos {
		if v <= 0 {
			return fmt.Errorf("config: %s must be > 0", k)
		}
	}
	nonneg := map[string]float64{
		"claude_launch_gap_s": c.ClaudeLaunchGapS, "network_wait_s": float64(c.NetworkWaitS),
		"auto_continue_grace_s": float64(c.AutoContinueGraceS), "auto_continue_max_age_h": float64(c.AutoContinueMaxAgeH),
		"journal_max_age_h": float64(c.JournalMaxAgeH), "journal_max_mb": float64(c.JournalMaxMB),
		"journal_max_file_mb": float64(c.JournalMaxFileMB), "closed_pane_retention_d": float64(c.ClosedPaneRetentionD),
	}
	for k, v := range nonneg {
		if v < 0 {
			return fmt.Errorf("config: %s must be >= 0", k)
		}
	}
	if c.SleepAtPercent < 0 || c.SleepAtPercent > 50 {
		return fmt.Errorf("config: sleep_at_percent must be 0..50")
	}
	return nil
}

// PowerStatus is the battery/AC state used to pick a tick.
type PowerStatus struct {
	OnAC       bool
	Percent    int // 0..100; -1 unknown
	HasBattery bool
}

// TickFor returns the scrollback tick interval for a power state (§7.5).
func (c Config) TickFor(p PowerStatus) time.Duration {
	var s int
	switch {
	case p.OnAC || !p.HasBattery || p.Percent < 0:
		s = c.Ticks.AC
	case p.Percent > 30:
		s = c.Ticks.BatteryHigh
	case p.Percent >= 10:
		s = c.Ticks.BatteryMid
	default:
		s = c.Ticks.BatteryLow
	}
	return time.Duration(s) * time.Second
}

// ShouldSleep reports whether Layer 0 should trigger (§12).
func (c Config) ShouldSleep(p PowerStatus) bool {
	return c.SleepAtPercent > 0 && p.HasBattery && !p.OnAC && p.Percent >= 0 && p.Percent <= c.SleepAtPercent
}
