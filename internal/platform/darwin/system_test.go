//go:build darwin

package darwin

import (
	"regexp"
	"testing"
	"time"
)

func TestBootTimeAndID(t *testing.T) {
	var s System
	bt, err := s.BootTime()
	if err != nil {
		t.Fatal(err)
	}
	if bt.After(time.Now()) || time.Since(bt) > 365*24*time.Hour {
		t.Fatalf("implausible boot time %v", bt)
	}
	id, err := s.BootID()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+\.\d{6}$`).MatchString(id) {
		t.Fatalf("boot id %q", id)
	}
	id2, _ := s.BootID()
	if id != id2 {
		t.Fatalf("boot id unstable: %q %q", id, id2)
	}
}

func TestParsePmset(t *testing.T) {
	out := []byte(`System-wide power settings:
Currently in use:
 standby              1
 Sleep On Power Button 1
 hibernatefile        /var/vm/sleepimage
 sleep                1 (sleep prevented by caffeinate)
 hibernatemode        3
`)
	m := ParsePmset(out)
	want := map[string]string{
		"standby":       "1",
		"hibernatefile": "/var/vm/sleepimage",
		"sleep":         "1 (sleep prevented by caffeinate)",
		"hibernatemode": "3",
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %q, want %q", k, m[k], v)
		}
	}
}

func TestSleepConfigLive(t *testing.T) {
	m, err := SleepConfig() // runs `pmset -g` only (read only)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m["hibernatemode"]; !ok {
		t.Logf("pmset -g has no hibernatemode: %v", m)
	}
	if len(m) == 0 {
		t.Fatal("no settings parsed")
	}
}
