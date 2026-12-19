//go:build darwin

package darwin

/*
#include "power_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"runtime/cgo"
	"sync"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// WillSleepTimeout bounds how long the will-sleep callback may delay system sleep.
const WillSleepTimeout = 5 * time.Second

// Power reads battery state and delivers power/sleep notifications through IOKit.
type Power struct{}

// Status returns the current power source state.
func (Power) Status() (policy.PowerStatus, error) {
	var st C.lz_power_status
	if r := C.lz_power_status_get(&st); r != 0 {
		if r == -100 {
			return policy.PowerStatus{Percent: -1}, fmt.Errorf("power: load IOKit: %s", C.GoString(C.lz_load_error()))
		}
		return policy.PowerStatus{Percent: -1}, fmt.Errorf("power: IOPSCopyPowerSources failed (%d)", int(r))
	}
	return policy.PowerStatus{
		OnAC:       st.on_ac != 0,
		Percent:    int(st.percent),
		HasBattery: st.has_battery != 0,
	}, nil
}

// powerSub is the Go side of one Subscribe call, reached from C through a cgo.Handle.
type powerSub struct {
	fn func(ports.PowerEvent)
	mu sync.Mutex // serialises fn calls
}

func (s *powerSub) deliver(ev ports.PowerEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { _ = recover() }() // a panicking callback must not cross into C
	s.fn(ev)
}

//export lzPowerEvent
func lzPowerEvent(h C.uintptr_t, kind C.int) {
	s, ok := cgo.Handle(h).Value().(*powerSub)
	if !ok {
		return
	}
	switch kind {
	case C.LZ_EV_CHANGED:
		st, err := Power{}.Status()
		if err != nil {
			return
		}
		s.deliver(ports.PowerEvent{Kind: ports.PowerChanged, Status: st})
	case C.LZ_EV_WILL_SLEEP:
		st, _ := Power{}.Status()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.deliver(ports.PowerEvent{Kind: ports.PowerWillSleep, Status: st})
		}()
		t := time.NewTimer(WillSleepTimeout)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		}
	case C.LZ_EV_DID_WAKE:
		st, _ := Power{}.Status()
		s.deliver(ports.PowerEvent{Kind: ports.PowerDidWake, Status: st})
	}
}

// Subscribe delivers power-source changes and sleep/wake notifications to fn until ctx is
// cancelled. It runs a CFRunLoop on a dedicated OS thread and never polls. On will-sleep,
// fn is called synchronously (bounded by WillSleepTimeout) before sleep is allowed.
// Subscribe returns nil after ctx is cancelled.
func (Power) Subscribe(ctx context.Context, fn func(ports.PowerEvent)) error {
	h := cgo.NewHandle(&powerSub{fn: fn})
	defer h.Delete()

	type started struct {
		sub *C.lz_power_sub
		err error
	}
	ready := make(chan started, 1)
	finished := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(finished)
		var cerr C.int
		sub := C.lz_power_sub_new(C.uintptr_t(h), &cerr)
		if sub == nil {
			if cerr == 100 {
				ready <- started{err: fmt.Errorf("power: load IOKit: %s", C.GoString(C.lz_load_error()))}
				return
			}
			ready <- started{err: fmt.Errorf("power: subscribe setup failed (step %d)", int(cerr))}
			return
		}
		ready <- started{sub: sub}
		C.lz_power_sub_run(sub)
	}()
	st := <-ready
	if st.err != nil {
		<-finished
		return st.err
	}
	defer C.lz_power_sub_free(st.sub) // after the run loop has returned
	select {
	case <-ctx.Done():
		C.lz_power_sub_stop(st.sub)
		<-finished
		return nil
	case <-finished: // run loop ended on its own (no sources)
		return fmt.Errorf("power: run loop exited unexpectedly")
	}
}

// SleepNow puts the machine to sleep via IOPMSleepSystem, falling back to `pmset sleepnow`.
func (Power) SleepNow() error {
	if r := C.lz_sleep_now(); r == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "/usr/bin/pmset", "sleepnow").CombinedOutput(); err != nil {
		return fmt.Errorf("power: pmset sleepnow: %w (%s)", err, out)
	}
	return nil
}
