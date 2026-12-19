//go:build darwin

package darwin

/*
#include <notify.h>
#include <stdlib.h>
#include <unistd.h>
*/
import "C"

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// libnotify keys posted by powerd (verified with notifyutil on macOS 27).
const (
	keyPercent    = "com.apple.system.powersources.percent"
	keySource     = "com.apple.system.powersources.source"
	keyPowerState = "com.apple.powermanagement.systempowerstate"
)

// Bits of the percent key's state (IOKit IOPSPrivate "time remaining notify" bits).
const (
	psExternalBit = 1 << 16 // on AC
	psValidBit    = 1 << 19 // state is valid (a battery exists)
)

// NotifyPower implements ports.Power with libSystem's notify(3) only — no CoreFoundation or
// IOKit is loaded, which keeps the daemon's RSS ~8 MB lower than the IOKit Power (DECISIONS D19).
// Sleep/wake transitions are seen as posts of the system power state key; unlike IOKit, the
// system doesn't wait for us, so the final snapshot on sleep is best effort (ticks and the
// Layer 0 threshold cover the low-battery case).
type NotifyPower struct{}

func notifyState(name string) (uint64, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var tok C.int
	if st := C.notify_register_check(cname, &tok); st != C.NOTIFY_STATUS_OK {
		return 0, fmt.Errorf("notify_register_check %s: status %d", name, st)
	}
	defer C.notify_cancel(tok)
	var v C.uint64_t
	if st := C.notify_get_state(tok, &v); st != C.NOTIFY_STATUS_OK {
		return 0, fmt.Errorf("notify_get_state %s: status %d", name, st)
	}
	return uint64(v), nil
}

// StatusFromPercentState decodes the percent key's state.
func StatusFromPercentState(v uint64) policy.PowerStatus {
	if v&psValidBit == 0 {
		return policy.PowerStatus{OnAC: true, Percent: -1, HasBattery: false}
	}
	return policy.PowerStatus{OnAC: v&psExternalBit != 0, Percent: int(v & 0xff), HasBattery: true}
}

// Status implements ports.Power.
func (NotifyPower) Status() (policy.PowerStatus, error) {
	v, err := notifyState(keyPercent)
	if err != nil {
		return policy.PowerStatus{OnAC: true, Percent: -1}, err
	}
	return StatusFromPercentState(v), nil
}

// Subscribe implements ports.Power: blocks until ctx is done, delivering power-source changes
// and sleep/wake transitions. Zero wakeups when nothing is posted.
func (p NotifyPower) Subscribe(ctx context.Context, fn func(ports.PowerEvent)) error {
	var fd C.int = -1
	toks := map[int32]string{}
	wakeKey := fmt.Sprintf("com.lazarus.power.wake.%d", os.Getpid())
	for _, k := range []string{keyPercent, keySource, keyPowerState, wakeKey} {
		ck := C.CString(k)
		var tok C.int
		flags := C.int(0)
		if fd >= 0 {
			flags = C.NOTIFY_REUSE
		}
		st := C.notify_register_file_descriptor(ck, &fd, flags, &tok)
		C.free(unsafe.Pointer(ck))
		if st != C.NOTIFY_STATUS_OK {
			for t := range toks {
				C.notify_cancel(C.int(t))
			}
			return fmt.Errorf("notify_register_file_descriptor %s: status %d", k, st)
		}
		toks[int32(tok)] = k
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			for t := range toks {
				C.notify_cancel(C.int(t)) // the last cancel closes the shared descriptor
			}
		})
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// wake the blocked read with a private key, then the loop returns
			ck := C.CString(wakeKey)
			C.notify_post(ck)
			C.free(unsafe.Pointer(ck))
		case <-done:
		}
	}()
	defer stop()
	buf := make([]byte, 4)
	last, _ := p.Status()
	for {
		n, err := unix.Read(int(fd), buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n != 4 {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("notify read: %v", err)
		}
		tok := int32(binary.BigEndian.Uint32(buf))
		if ctx.Err() != nil || toks[tok] == wakeKey {
			return nil
		}
		switch toks[tok] {
		case keyPercent, keySource:
			st, err := p.Status()
			if err == nil && st != last {
				last = st
				fn(ports.PowerEvent{Kind: ports.PowerChanged, Status: st})
			}
		case keyPowerState:
			// A sleep/wake transition: treat as will-sleep (take a final snapshot now).
			st, _ := p.Status()
			fn(ports.PowerEvent{Kind: ports.PowerWillSleep, Status: st})
		}
	}
}

// SleepNow implements ports.Power (IOKit is loaded only here, at the Layer 0 threshold).
func (NotifyPower) SleepNow() error { return Power{}.SleepNow() }
