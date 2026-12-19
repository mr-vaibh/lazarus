package policy

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDefaultsValid(t *testing.T) {
	c := Defaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.ClaudeLaunchBatch != 4 || c.ClaudeLaunchGapS != 1.5 || c.KeepSnapshots != 50 || !c.AutoContinue {
		t.Fatalf("unexpected defaults %+v", c)
	}
}

func TestValidateErrors(t *testing.T) {
	cases := map[string]func(*Config){
		"terminal":                func(c *Config) { c.Terminal = "xterm" },
		"restore_on_clean_quit":   func(c *Config) { c.RestoreOnCleanQuit = "maybe" },
		"auto_restart_mode":       func(c *Config) { c.AutoRestartMode = "yolo" },
		"claude_launch_batch":     func(c *Config) { c.ClaudeLaunchBatch = 0 },
		"keep_snapshots":          func(c *Config) { c.KeepSnapshots = -1 },
		"ticks.battery_low":       func(c *Config) { c.Ticks.BatteryLow = 0 },
		"claude_launch_gap_s":     func(c *Config) { c.ClaudeLaunchGapS = -1 },
		"journal_max_mb":          func(c *Config) { c.JournalMaxMB = -5 },
		"sleep_at_percent":        func(c *Config) { c.SleepAtPercent = 51 },
		"closed_pane_retention_d": func(c *Config) { c.ClosedPaneRetentionD = -1 },
	}
	for key, mut := range cases {
		c := Defaults()
		mut(&c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: got %v", key, err)
		}
	}
	c := Defaults()
	c.SleepAtPercent = -1
	if c.Validate() == nil {
		t.Error("negative sleep_at_percent accepted")
	}
}

func TestTickFor(t *testing.T) {
	c := Defaults()
	cases := []struct {
		p    PowerStatus
		want time.Duration
	}{
		{PowerStatus{OnAC: true, Percent: 5, HasBattery: true}, 10 * time.Minute},
		{PowerStatus{HasBattery: false, Percent: -1}, 10 * time.Minute},
		{PowerStatus{HasBattery: true, Percent: -1}, 10 * time.Minute},
		{PowerStatus{HasBattery: true, Percent: 31}, 2 * time.Minute},
		{PowerStatus{HasBattery: true, Percent: 30}, 30 * time.Second},
		{PowerStatus{HasBattery: true, Percent: 10}, 30 * time.Second},
		{PowerStatus{HasBattery: true, Percent: 9}, 15 * time.Second},
	}
	for _, tc := range cases {
		if got := c.TickFor(tc.p); got != tc.want {
			t.Errorf("%+v: got %v want %v", tc.p, got, tc.want)
		}
	}
}

func TestShouldSleep(t *testing.T) {
	c := Defaults() // 3 %
	if !c.ShouldSleep(PowerStatus{HasBattery: true, Percent: 3}) {
		t.Error("3% should sleep")
	}
	if c.ShouldSleep(PowerStatus{HasBattery: true, Percent: 4}) || c.ShouldSleep(PowerStatus{HasBattery: true, OnAC: true, Percent: 1}) ||
		c.ShouldSleep(PowerStatus{HasBattery: true, Percent: -1}) || c.ShouldSleep(PowerStatus{Percent: 1}) {
		t.Error("should not sleep")
	}
	c.SleepAtPercent = 0
	if c.ShouldSleep(PowerStatus{HasBattery: true, Percent: 0}) {
		t.Error("disabled")
	}
}

func sp(s string) *string { return &s }

func TestPendingSurvivesNewBootSnapshots(t *testing.T) {
	metas := []SnapMeta{
		{ID: "01", BootID: "old"}, {ID: "02", BootID: "old"}, {ID: "03", BootID: "old"},
		{ID: "04", BootID: "old"}, {ID: "05", BootID: "old"}, {ID: "06", BootID: "old"},
	}
	want := []string{"03", "04", "05", "06"} // newest + PendingFallbacks older ones
	if got := PendingCandidates(metas, "new"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// Many snapshots in the new boot never replace the pending one.
	for i := 0; i < 20; i++ {
		metas = append(metas, SnapMeta{ID: "1" + string(rune('a'+i)), BootID: "new", TerminalRunning: true})
	}
	if got := PendingCandidates(metas, "new"); !reflect.DeepEqual(got, want) {
		t.Fatalf("after new-boot snapshots: got %v want %v", got, want)
	}
	prot := Protected(metas, "new")
	for _, id := range want {
		if !prot[id] {
			t.Errorf("pending %s not protected", id)
		}
	}
	// The newest same-boot snapshots are protected too.
	if !prot[metas[len(metas)-1].ID] {
		t.Error("newest same-boot snapshot not protected")
	}
	if prot["01"] || prot["02"] {
		t.Error("old fallbacks beyond limit protected")
	}
}

func TestPendingRestoredIsNotPending(t *testing.T) {
	metas := []SnapMeta{{ID: "1", BootID: "old"}, {ID: "2", BootID: "old", RestoredInBoot: sp("new")}, {ID: "3", BootID: "new"}}
	if got := PendingCandidates(metas, "new"); got != nil {
		t.Fatalf("restored snapshot still pending: %v", got)
	}
}

func TestPendingSkipsRestoredFallbacks(t *testing.T) {
	// Two crashes: boot A restored in B, then B crashed. Pending is B's newest; A's are not fallbacks.
	metas := []SnapMeta{{ID: "1", BootID: "A", RestoredInBoot: sp("B")}, {ID: "2", BootID: "B"}, {ID: "3", BootID: "B"}}
	if got := PendingCandidates(metas, "C"); !reflect.DeepEqual(got, []string{"2", "3"}) {
		t.Fatalf("got %v", got)
	}
	// Interleaved older boot in between is skipped.
	metas = []SnapMeta{{ID: "1", BootID: "B"}, {ID: "2", BootID: "X"}, {ID: "3", BootID: "B"}}
	if got := PendingCandidates(metas, "C"); !reflect.DeepEqual(got, []string{"1", "3"}) {
		t.Fatalf("got %v", got)
	}
}

func TestPendingNone(t *testing.T) {
	if PendingCandidates(nil, "b") != nil {
		t.Fatal("empty")
	}
	if PendingCandidates([]SnapMeta{{ID: "1", BootID: "b"}}, "b") != nil {
		t.Fatal("only current boot → nothing pending")
	}
}

func TestSameBootCandidates(t *testing.T) {
	var metas []SnapMeta
	for i := 0; i < 8; i++ {
		metas = append(metas, SnapMeta{ID: string(rune('a' + i)), BootID: "b", TerminalRunning: i != 7})
	}
	metas = append(metas, SnapMeta{ID: "z", BootID: "other", TerminalRunning: true})
	got := SameBootCandidates(metas, "b")
	if !reflect.DeepEqual(got, []string{"d", "e", "f", "g"}) {
		t.Fatalf("got %v", got)
	}
}

func TestDecideContinue(t *testing.T) {
	crash := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	now := crash.Add(5 * time.Minute)
	day := 24 * time.Hour
	if d := DecideContinue(nil, "s1", "sess", crash, now, day); d != ContinueYes {
		t.Fatalf("fresh: %v", d)
	}
	// once per crash
	prev := []ContinueRecord{{SnapshotID: "s1", SessionID: "sess", ContinuedAt: crash.Add(-time.Hour)}}
	if d := DecideContinue(prev, "s1", "sess", crash, now, day); d != ContinueAlreadyDone {
		t.Fatalf("once: %v", d)
	}
	// other sessions are unaffected
	if d := DecideContinue(prev, "s1", "other", crash, now, day); d != ContinueYes {
		t.Fatalf("other: %v", d)
	}
	// loop: continued 90 s before this crash, from an older snapshot
	prev = []ContinueRecord{{SnapshotID: "s0", SessionID: "sess", ContinuedAt: crash.Add(-90 * time.Second)}}
	if d := DecideContinue(prev, "s1", "sess", crash, now, day); d != ContinueLoop {
		t.Fatalf("loop: %v", d)
	}
	// continued long ago → fine
	prev = []ContinueRecord{{SnapshotID: "s0", SessionID: "sess", ContinuedAt: crash.Add(-3 * time.Minute)}}
	if d := DecideContinue(prev, "s1", "sess", crash, now, day); d != ContinueYes {
		t.Fatalf("not loop: %v", d)
	}
	// stale
	if d := DecideContinue(nil, "s1", "sess", crash, crash.Add(25*time.Hour), day); d != ContinueAskStale {
		t.Fatalf("stale: %v", d)
	}
	// unknown crash time → never stale / loop
	if d := DecideContinue(prev, "s1", "sess", time.Time{}, now, day); d != ContinueYes {
		t.Fatalf("zero crash: %v", d)
	}
	if d := DecideContinue(nil, "s1", "sess", crash, crash.Add(100*time.Hour), 0); d != ContinueYes {
		t.Fatalf("no max age: %v", d)
	}
}
