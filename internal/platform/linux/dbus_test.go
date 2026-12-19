//go:build linux

package linux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/mr-vaibh/lazarus/internal/core/ports"
)

// sessionOrSkip returns a session-bus connection or skips (containers without dbus).
func sessionOrSkip(t *testing.T) *dbus.Conn {
	t.Helper()
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("no session bus (run under dbus-run-session to test D-Bus code)")
	}
	c, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Skipf("no session bus: %v", err)
	}
	return c
}

// fakeProps implements org.freedesktop.DBus.Properties for one object.
type fakeProps struct {
	mu    sync.Mutex
	iface string
	props map[string]dbus.Variant
}

func (f *fakeProps) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.props[name]
	if !ok || iface != f.iface {
		return dbus.Variant{}, dbus.MakeFailedError(errors.New("no such property " + name))
	}
	return v, nil
}

func (f *fakeProps) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]dbus.Variant{}
	for k, v := range f.props {
		out[k] = v
	}
	return out, nil
}

func (f *fakeProps) set(k string, v any) {
	f.mu.Lock()
	f.props[k] = dbus.MakeVariant(v)
	f.mu.Unlock()
}

// fakeLogind implements the bits of org.freedesktop.login1.Manager that Power uses.
type fakeLogind struct {
	mu       sync.Mutex
	inhibits int
	readEnds []*os.File
	sth      string
}

func (l *fakeLogind) Inhibit(what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
	if what != "sleep:shutdown" || who != "lazarus" || mode != "delay" {
		return 0, dbus.MakeFailedError(errors.New("unexpected inhibit " + what + " " + mode))
	}
	r, w, err := os.Pipe()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	l.mu.Lock()
	l.inhibits++
	l.readEnds = append(l.readEnds, r)
	l.mu.Unlock()
	fd, err := unix.Dup(int(w.Fd()))
	_ = w.Close()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	go func() { time.Sleep(time.Second); _ = unix.Close(fd) }() // our copy, after it was sent
	return dbus.UnixFD(fd), nil
}

func (l *fakeLogind) CanSuspend() (string, *dbus.Error) { return "yes", nil }
func (l *fakeLogind) CanSuspendThenHibernate() (string, *dbus.Error) {
	return l.sth, nil
}

func TestPowerOverFakeBus(t *testing.T) {
	srv := sessionOrSkip(t)
	defer srv.Close()
	for _, n := range []string{upowerDest, logindDest} {
		r, err := srv.RequestName(n, dbus.NameFlagDoNotQueue)
		if err != nil || r != dbus.RequestNameReplyPrimaryOwner {
			t.Skipf("cannot own %s on this bus: %v", n, err)
		}
	}
	root := &fakeProps{iface: upowerIface, props: map[string]dbus.Variant{"OnBattery": dbus.MakeVariant(true)}}
	disp := &fakeProps{iface: upowerDevice, props: map[string]dbus.Variant{
		"IsPresent": dbus.MakeVariant(true), "Type": dbus.MakeVariant(uint32(2)), "Percentage": dbus.MakeVariant(55.6)}}
	lg := &fakeLogind{sth: "yes"}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(srv.Export(root, upowerPath, "org.freedesktop.DBus.Properties"))
	must(srv.Export(disp, upowerDisplay, "org.freedesktop.DBus.Properties"))
	must(srv.Export(lg, logindPath, logindIface))

	p := Power{Bus: func() (*dbus.Conn, error) { return dbus.ConnectSessionBus() }}
	st, err := p.Status()
	if err != nil || st.OnAC || !st.HasBattery || st.Percent != 56 {
		t.Fatalf("status %+v %v", st, err)
	}

	var mu sync.Mutex
	var evs []ports.PowerEvent
	got := make(chan string, 16)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- p.Subscribe(ctx, func(e ports.PowerEvent) {
			mu.Lock()
			evs = append(evs, e)
			mu.Unlock()
			got <- e.Kind
		})
	}()
	wait := func(kind string) ports.PowerEvent {
		t.Helper()
		for {
			select {
			case k := <-got:
				if k == kind {
					mu.Lock()
					defer mu.Unlock()
					return evs[len(evs)-1]
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %s event", kind)
			}
		}
	}
	// wait for the inhibitor (Subscribe is ready once it holds one)
	for i := 0; ; i++ {
		lg.mu.Lock()
		n := lg.inhibits
		lg.mu.Unlock()
		if n == 1 {
			break
		}
		if i > 300 {
			t.Fatal("no inhibitor taken")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)

	// battery change
	disp.set("Percentage", 20.0)
	must(srv.Emit(upowerDisplay, "org.freedesktop.DBus.Properties.PropertiesChanged", upowerDevice,
		map[string]dbus.Variant{"Percentage": dbus.MakeVariant(20.0)}, []string{}))
	if e := wait(ports.PowerChanged); e.Status.Percent != 20 {
		t.Fatalf("changed %+v", e)
	}

	// sleep: fn runs, then the inhibitor fd is released (pipe read end sees EOF)
	must(srv.Emit(logindPath, logindIface+".PrepareForSleep", true))
	wait(ports.PowerWillSleep)
	lg.mu.Lock()
	r := lg.readEnds[0]
	lg.mu.Unlock()
	eof := make(chan struct{})
	go func() { b := make([]byte, 1); _, _ = r.Read(b); close(eof) }()
	select {
	case <-eof:
	case <-time.After(5 * time.Second):
		t.Fatal("inhibitor not released after will-sleep")
	}
	must(srv.Emit(logindPath, logindIface+".PrepareForSleep", false))
	wait(ports.PowerDidWake)
	time.Sleep(100 * time.Millisecond)
	lg.mu.Lock()
	if lg.inhibits != 2 {
		t.Fatalf("inhibitor not re-taken after wake: %d", lg.inhibits)
	}
	lg.mu.Unlock()
	must(srv.Emit(logindPath, logindIface+".PrepareForShutdown", true))
	wait(ports.PowerWillShutdown)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Subscribe did not return after cancel")
	}

	var verbs []string
	p.Systemctl = func(a ...string) error { verbs = append(verbs, strings.Join(a, " ")); return nil }
	must(p.SleepNow())
	lg.sth = "no"
	must(p.SleepNow())
	if strings.Join(verbs, ",") != "suspend-then-hibernate,suspend" {
		t.Fatalf("sleep verbs %v", verbs)
	}
}

func TestPowerNoBus(t *testing.T) {
	p := Power{Bus: func() (*dbus.Conn, error) { return nil, errors.New("no bus") }, SysfsRoot: t.TempDir()}
	if err := p.Subscribe(context.Background(), func(ports.PowerEvent) {}); err == nil {
		t.Fatal("Subscribe without a bus must fail")
	}
	if err := p.SleepNow(); err == nil {
		t.Fatal("SleepNow without a bus must fail")
	}
	if st, err := p.Status(); err != nil || st.HasBattery || !st.OnAC {
		t.Fatalf("status without bus falls back to sysfs: %+v %v", st, err)
	}
}

func TestSecretServiceUnavailable(t *testing.T) {
	s := SecretService{Bus: func() (*dbus.Conn, error) { return nil, errors.New("no bus") }}
	if err := s.Put("k", "v"); err == nil {
		t.Fatal("Put must fail")
	}
	if _, err := s.Get("k"); err == nil {
		t.Fatal("Get must fail")
	}
	if _, err := s.List(""); err == nil {
		t.Fatal("List must fail")
	}
}

// TestSecretServiceReal needs a Secret Service on the session bus (e.g. gnome-keyring
// started with --unlock in the test container). It uses its own application attribute.
func TestSecretServiceReal(t *testing.T) {
	c := sessionOrSkip(t)
	var has bool
	err := c.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, ssDest).Store(&has)
	_ = c.Close()
	if err != nil || !has {
		// activatable services start on first call; try it
		if _, err := (SecretService{App: "lazarus-probe"}).List(""); err != nil {
			t.Skipf("no Secret Service on the session bus: %v", err)
		}
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	s := SecretService{App: "lazarus-test-" + hex.EncodeToString(b)}
	k1, k2 := "lazarus/pane-1/API_KEY", "lazarus/pane-2/TOKEN"
	defer func() { _ = s.Delete(k1); _ = s.Delete(k2) }()
	if _, err := s.Get(k1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing key: %v", err)
	}
	if err := s.Put(k1, "s3cr3t"); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(k1, "v2 with ünïcode"); err != nil { // replace
		t.Fatal(err)
	}
	if err := s.Put(k2, "x"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get(k1); err != nil || v != "v2 with ünïcode" {
		t.Fatalf("get %q %v", v, err)
	}
	keys, err := s.List("lazarus/pane-1/")
	if err != nil || len(keys) != 1 || keys[0] != k1 {
		t.Fatalf("list %v %v", keys, err)
	}
	if all, _ := s.List(""); len(all) != 2 {
		t.Fatalf("list all %v", all)
	}
	if err := s.Delete(k1); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(k1); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	if _, err := s.Get(k1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestNotifierDBusFake(t *testing.T) {
	srv := sessionOrSkip(t)
	defer srv.Close()
	if r, err := srv.RequestName("org.freedesktop.Notifications", dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Skip("cannot own org.freedesktop.Notifications")
	}
	n := &fakeNotify{}
	if err := srv.Export(n, "/org/freedesktop/Notifications", "org.freedesktop.Notifications"); err != nil {
		t.Fatal(err)
	}
	if err := (Notifier{}).Notify("Lazarus", "hello"); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.got != "Lazarus|Lazarus|hello" {
		t.Fatalf("got %q", n.got)
	}
}

type fakeNotify struct {
	mu  sync.Mutex
	got string
}

func (f *fakeNotify) Notify(app string, replaces uint32, icon, summary, body string, actions []string, hints map[string]dbus.Variant, timeout int32) (uint32, *dbus.Error) {
	f.mu.Lock()
	f.got = app + "|" + summary + "|" + body
	f.mu.Unlock()
	return 1, nil
}
