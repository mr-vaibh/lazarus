//go:build darwin

package darwin

import (
	"context"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// Never call SleepNow in tests.

func TestPowerStatus(t *testing.T) {
	st, err := Power{}.Status()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("power status: %+v", st)
	if st.HasBattery && (st.Percent < 0 || st.Percent > 100) {
		t.Fatalf("battery percent out of range: %+v", st)
	}
	if !st.HasBattery && !st.OnAC {
		t.Fatalf("no battery but not on AC: %+v", st)
	}
}

func TestPowerSubscribeCancel(t *testing.T) {
	for i := 0; i < 3; i++ { // repeated subscribe/unsubscribe must not leak or hang
		ctx, cancel := context.WithCancel(context.Background())
		errc := make(chan error, 1)
		go func() { errc <- Power{}.Subscribe(ctx, func(ports.PowerEvent) {}) }()
		time.Sleep(100 * time.Millisecond)
		cancel()
		select {
		case err := <-errc:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Subscribe did not return after cancel")
		}
	}
}

func TestPowerSubscribeImmediateCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- Power{}.Subscribe(ctx, func(ports.PowerEvent) {}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Subscribe did not return")
	}
}
