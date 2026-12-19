package snapshot

import (
	"testing"
	"time"
)

func TestEngineDebounce(t *testing.T) {
	e := NewEngine()
	t0 := time.Unix(1000, 0)
	if _, ok := e.Due(); ok {
		t.Fatal("nothing dirty")
	}
	e.Mark(Dirty{}, t0) // empty marks are ignored
	if _, ok := e.Due(); ok {
		t.Fatal("empty mark made it due")
	}
	e.Mark(Dirty{Tmux: map[string]bool{"/s1": true}}, t0)
	e.Mark(Dirty{Terminal: true}, t0.Add(300*time.Millisecond)) // combined, doesn't push the deadline
	e.Mark(Dirty{Tmux: map[string]bool{"/s2": true}}, t0.Add(400*time.Millisecond))
	at, ok := e.Due()
	if !ok || !at.Equal(t0.Add(500*time.Millisecond)) {
		t.Fatalf("due %v %v", at, ok)
	}
	d := e.Take(at)
	if !d.Terminal || !d.Tmux["/s1"] || !d.Tmux["/s2"] || d.Panes {
		t.Fatalf("took %+v", d)
	}
	if _, ok := e.Due(); ok {
		t.Fatal("still due after Take")
	}
}

func TestEngineThrottlesActivityOnly(t *testing.T) {
	e := NewEngine()
	t0 := time.Unix(1000, 0)
	e.Mark(Dirty{Full: true}, t0)
	e.Take(t0.Add(500 * time.Millisecond))
	// Activity-only change shortly after a write waits for ActivityMin.
	e.Mark(Dirty{Panes: true}, t0.Add(time.Second))
	at, _ := e.Due()
	if want := t0.Add(500*time.Millisecond + 30*time.Second); !at.Equal(want) {
		t.Fatalf("activity due %v want %v", at, want)
	}
	// A structural change arriving meanwhile is saved promptly.
	e.Mark(Dirty{Scroll: true}, t0.Add(2*time.Second))
	at, _ = e.Due()
	if want := t0.Add(1500 * time.Millisecond); !at.Equal(want) {
		t.Fatalf("structural due %v want %v", at, want)
	}
	d := e.Take(at)
	if !d.Panes || !d.Scroll {
		t.Fatalf("%+v", d)
	}
	// Long after the last write, activity-only is just debounced.
	e.Mark(Dirty{Shells: true}, t0.Add(time.Hour))
	at, _ = e.Due()
	if want := t0.Add(time.Hour + 500*time.Millisecond); !at.Equal(want) {
		t.Fatalf("late activity due %v want %v", at, want)
	}
}

func TestDirtyFlags(t *testing.T) {
	if (Dirty{}).Any() || (Dirty{Panes: true}).Structural() || (Dirty{Shells: true}).Structural() {
		t.Fatal("flags")
	}
	for _, d := range []Dirty{{Terminal: true}, {Full: true}, {Scroll: true}, {Tmux: map[string]bool{"x": true}}} {
		if !d.Any() || !d.Structural() {
			t.Fatalf("%+v", d)
		}
	}
}
