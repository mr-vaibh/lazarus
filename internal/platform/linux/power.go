//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/mr-vaibh/lazarus/internal/core/policy"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

const (
	upowerDest    = "org.freedesktop.UPower"
	upowerPath    = dbus.ObjectPath("/org/freedesktop/UPower")
	upowerDisplay = dbus.ObjectPath("/org/freedesktop/UPower/devices/DisplayDevice")
	upowerIface   = "org.freedesktop.UPower"
	upowerDevice  = "org.freedesktop.UPower.Device"
	upowerTypeBat = uint32(2)
)

// Power reads battery state from UPower (falling back to /sys/class/power_supply) and
// delivers sleep/shutdown notifications from logind, holding a "delay" inhibitor so a final
// snapshot can be written before the machine sleeps.
type Power struct {
	// Bus opens the bus that hosts UPower and logind; default: a private system-bus
	// connection. Tests point it at a private bus with fake services.
	Bus func() (*dbus.Conn, error)
	// SysfsRoot is the power_supply class directory; default /sys/class/power_supply.
	SysfsRoot string
	// Systemctl runs systemctl for SleepNow; default exec.
	Systemctl func(args ...string) error
}

func (p Power) bus() (*dbus.Conn, error) {
	if p.Bus != nil {
		return p.Bus()
	}
	return systemBus()
}

// Status returns the current power source state: UPower if reachable, else sysfs.
func (p Power) Status() (policy.PowerStatus, error) {
	c, err := p.bus()
	if err == nil {
		st, uerr := upowerStatus(c)
		_ = c.Close()
		if uerr == nil {
			return st, nil
		}
		err = uerr
	}
	st, serr := p.sysfsStatus()
	if serr != nil {
		return policy.PowerStatus{Percent: -1, OnAC: true}, errors.Join(err, serr)
	}
	return st, nil
}

func upowerStatus(c *dbus.Conn) (policy.PowerStatus, error) {
	st := policy.PowerStatus{Percent: -1, OnAC: true}
	ob, err := getProp(c.Object(upowerDest, upowerPath), upowerIface, "OnBattery")
	if err != nil {
		return st, fmt.Errorf("upower: %w", err)
	}
	onBat, _ := ob.Value().(bool)
	st.OnAC = !onBat
	dev := c.Object(upowerDest, upowerDisplay)
	var props map[string]dbus.Variant
	if err := dev.Call("org.freedesktop.DBus.Properties.GetAll", 0, upowerDevice).Store(&props); err != nil {
		return st, fmt.Errorf("upower display device: %w", err)
	}
	present, _ := props["IsPresent"].Value().(bool)
	typ, _ := props["Type"].Value().(uint32)
	pct, _ := props["Percentage"].Value().(float64)
	if present && typ == upowerTypeBat {
		st.HasBattery = true
		st.Percent = int(math.Round(pct))
	}
	return st, nil
}

func readTrim(p string) string {
	b, err := os.ReadFile(p) // #nosec G304 -- sysfs path
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// sysfsStatus reads /sys/class/power_supply: system batteries (scope != Device) and mains.
func (p Power) sysfsStatus() (policy.PowerStatus, error) {
	root := p.SysfsRoot
	if root == "" {
		root = "/sys/class/power_supply"
	}
	st := policy.PowerStatus{Percent: -1, OnAC: true}
	ents, err := os.ReadDir(root)
	if err != nil {
		return st, fmt.Errorf("power_supply: %w", err)
	}
	sum, n, discharging, mains := 0, 0, false, false
	for _, e := range ents {
		d := filepath.Join(root, e.Name())
		switch readTrim(filepath.Join(d, "type")) {
		case "Battery":
			if strings.EqualFold(readTrim(filepath.Join(d, "scope")), "Device") {
				continue // mouse, keyboard
			}
			if c, err := strconv.Atoi(readTrim(filepath.Join(d, "capacity"))); err == nil {
				sum += c
				n++
			}
			if readTrim(filepath.Join(d, "status")) == "Discharging" {
				discharging = true
			}
		case "Mains", "USB", "USB_C":
			if readTrim(filepath.Join(d, "online")) == "1" {
				mains = true
			}
		}
	}
	if n > 0 {
		st.HasBattery, st.Percent = true, sum/n
		st.OnAC = mains || !discharging
	}
	return st, nil
}

// inhibitor is a logind "delay" inhibitor lock (a file descriptor).
type inhibitor struct {
	c  *dbus.Conn
	fd int
}

func (in *inhibitor) take() error {
	if in.fd >= 0 {
		return nil
	}
	var fd dbus.UnixFD
	err := in.c.Object(logindDest, logindPath).Call(logindIface+".Inhibit", 0,
		"sleep:shutdown", "lazarus", "save state", "delay").Store(&fd)
	if err != nil {
		return fmt.Errorf("logind inhibit: %w", err)
	}
	in.fd = int(fd)
	return nil
}

func (in *inhibitor) release() {
	if in.fd >= 0 {
		_ = unix.Close(in.fd)
		in.fd = -1
	}
}

// Subscribe delivers battery changes (UPower PropertiesChanged) and sleep/shutdown events
// (logind PrepareForSleep / PrepareForShutdown) to fn until ctx is cancelled. It never polls.
// A delay inhibitor is held while running: on PrepareForSleep(true) fn runs synchronously
// (will-sleep), then the inhibitor is released so sleep proceeds; it is taken again on wake.
// Subscribe returns nil after ctx is cancelled, or an error if neither UPower nor logind
// can be reached.
func (p Power) Subscribe(ctx context.Context, fn func(ports.PowerEvent)) error {
	c, err := p.bus()
	if err != nil {
		return fmt.Errorf("power: %w", err)
	}
	var once sync.Once
	closeConn := func() { once.Do(func() { _ = c.Close() }) }
	defer closeConn()

	hasUPower := false
	if _, err := upowerStatus(c); err == nil {
		hasUPower = true
	}
	_, lerr := logindCan(c, "CanSuspend")
	hasLogind := lerr == nil
	if !hasUPower && !hasLogind {
		return fmt.Errorf("power: neither UPower nor logind on the bus (%v)", lerr)
	}
	ch := make(chan *dbus.Signal, 32)
	c.Signal(ch)
	if hasUPower {
		if err := c.AddMatchSignal(dbus.WithMatchSender(upowerDest), dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged")); err != nil {
			return fmt.Errorf("power: match upower: %w", err)
		}
	}
	in := &inhibitor{c: c, fd: -1}
	defer in.release()
	if hasLogind {
		for _, m := range []string{"PrepareForSleep", "PrepareForShutdown"} {
			if err := c.AddMatchSignal(dbus.WithMatchSender(logindDest), dbus.WithMatchObjectPath(logindPath),
				dbus.WithMatchInterface(logindIface), dbus.WithMatchMember(m)); err != nil {
				return fmt.Errorf("power: match logind: %w", err)
			}
		}
		_ = in.take() // without it we still get the signal, just no guaranteed delay
	}
	stop := context.AfterFunc(ctx, closeConn) // closing the connection closes ch
	defer stop()

	status := func() policy.PowerStatus {
		if hasUPower {
			if st, err := upowerStatus(c); err == nil {
				return st
			}
		}
		st, _ := p.sysfsStatus()
		return st
	}
	last := status()
	safe := func(ev ports.PowerEvent) {
		defer func() { _ = recover() }()
		fn(ev)
	}
	for sig := range ch {
		if ctx.Err() != nil {
			return nil
		}
		switch sig.Name {
		case "org.freedesktop.DBus.Properties.PropertiesChanged":
			st := status()
			if st != last {
				last = st
				safe(ports.PowerEvent{Kind: ports.PowerChanged, Status: st})
			}
		case logindIface + ".PrepareForSleep":
			if b, ok := sigBool(sig); ok && b {
				safe(ports.PowerEvent{Kind: ports.PowerWillSleep, Status: status()})
				in.release()
			} else if ok {
				_ = in.take()
				last = status()
				safe(ports.PowerEvent{Kind: ports.PowerDidWake, Status: last})
			}
		case logindIface + ".PrepareForShutdown":
			if b, ok := sigBool(sig); ok && b {
				safe(ports.PowerEvent{Kind: ports.PowerWillShutdown, Status: status()})
				in.release()
			} else if ok {
				_ = in.take() // shutdown was cancelled
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return errors.New("power: bus connection closed")
}

func sigBool(s *dbus.Signal) (bool, bool) {
	if len(s.Body) != 1 {
		return false, false
	}
	b, ok := s.Body[0].(bool)
	return b, ok
}

// SleepNow suspends: `systemctl suspend-then-hibernate` when logind says hibernation works
// (CanSuspendThenHibernate == "yes"), else `systemctl suspend`.
func (p Power) SleepNow() error {
	c, err := p.bus()
	if err != nil {
		return fmt.Errorf("power: sleep: %w", err)
	}
	can, cerr := logindCan(c, "CanSuspendThenHibernate")
	_ = c.Close()
	verb := "suspend"
	if cerr == nil && can == "yes" {
		verb = "suspend-then-hibernate"
	}
	run := p.Systemctl
	if run == nil {
		run = func(args ...string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput() // #nosec G204 -- fixed verbs
			if err != nil {
				return fmt.Errorf("systemctl %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return nil
		}
	}
	return run(verb)
}
