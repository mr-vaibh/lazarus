//go:build darwin

package darwin

import (
	"context"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

func TestStatusFromPercentState(t *testing.T) {
	if s := StatusFromPercentState(0x80017); s.OnAC || s.Percent != 23 || !s.HasBattery {
		t.Fatalf("%+v", s)
	}
	if s := StatusFromPercentState(0x90064); !s.OnAC || s.Percent != 100 {
		t.Fatalf("%+v", s)
	}
	if s := StatusFromPercentState(0); s.HasBattery || !s.OnAC {
		t.Fatalf("%+v", s)
	}
}

func TestNotifyPowerLive(t *testing.T) {
	st, err := NotifyPower{}.Status()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := Power{}.Status()
	if err == nil && (ref.Percent != st.Percent || ref.OnAC != st.OnAC) {
		t.Fatalf("notify %+v vs IOKit %+v", st, ref)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- NotifyPower{}.Subscribe(ctx, func(ports.PowerEvent) {}) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Subscribe did not return after cancel")
	}
}
