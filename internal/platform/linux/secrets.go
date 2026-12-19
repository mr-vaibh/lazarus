//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	ssDest       = "org.freedesktop.secrets"
	ssPath       = dbus.ObjectPath("/org/freedesktop/secrets")
	ssService    = "org.freedesktop.Secret.Service"
	ssCollection = "org.freedesktop.Secret.Collection"
	ssItem       = "org.freedesktop.Secret.Item"
	ssPrompt     = "org.freedesktop.Secret.Prompt"
)

// PromptTimeout bounds how long an unlock/confirm prompt of the keyring may stay open.
const PromptTimeout = 2 * time.Minute

// SecretService stores secrets through the freedesktop Secret Service API (GNOME Keyring,
// KWallet, KeePassXC) in the default collection. Items carry the attributes
// {"application": App, "key": key}. When no Secret Service is reachable every call
// returns an error; callers then don't store secrets and warn (§13.1).
type SecretService struct {
	// App is the "application" attribute; default "lazarus".
	App string
	// Bus opens the session bus; default a private session-bus connection.
	Bus func() (*dbus.Conn, error)
}

// secret is the Secret Service (oayays) Secret struct.
type secret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

func (s SecretService) app() string {
	if s.App == "" {
		return "lazarus"
	}
	return s.App
}

type ssConn struct {
	c       *dbus.Conn
	session dbus.ObjectPath
}

func (s SecretService) open() (*ssConn, error) {
	bus := s.Bus
	if bus == nil {
		bus = sessionBus
	}
	c, err := bus()
	if err != nil {
		return nil, fmt.Errorf("secret service: %w", err)
	}
	var out dbus.Variant
	var sess dbus.ObjectPath
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := c.Object(ssDest, ssPath).CallWithContext(ctx, ssService+".OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&out, &sess); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("secret service unavailable: %w", err)
	}
	return &ssConn{c: c, session: sess}, nil
}

func (sc *ssConn) close() {
	_ = sc.c.Object(ssDest, sc.session).Call("org.freedesktop.Secret.Session.Close", 0).Err
	_ = sc.c.Close()
}

func (sc *ssConn) svc() dbus.BusObject { return sc.c.Object(ssDest, ssPath) }

// prompt runs a Secret Service prompt (unlock/confirm) and waits for Completed.
func (sc *ssConn) prompt(p dbus.ObjectPath) error {
	if p == "" || p == "/" {
		return nil
	}
	ch := make(chan *dbus.Signal, 4)
	sc.c.Signal(ch)
	defer sc.c.RemoveSignal(ch)
	if err := sc.c.AddMatchSignal(dbus.WithMatchObjectPath(p), dbus.WithMatchInterface(ssPrompt), dbus.WithMatchMember("Completed")); err != nil {
		return err
	}
	if err := sc.c.Object(ssDest, p).Call(ssPrompt+".Prompt", 0, "").Err; err != nil {
		return fmt.Errorf("secret service prompt: %w", err)
	}
	t := time.NewTimer(PromptTimeout)
	defer t.Stop()
	for {
		select {
		case sig := <-ch:
			if sig == nil {
				return errors.New("secret service: connection closed during prompt")
			}
			if sig.Path != p || sig.Name != ssPrompt+".Completed" {
				continue
			}
			if len(sig.Body) > 0 {
				if dismissed, _ := sig.Body[0].(bool); dismissed {
					return errors.New("secret service: prompt dismissed")
				}
			}
			return nil
		case <-t.C:
			_ = sc.c.Object(ssDest, p).Call(ssPrompt+".Dismiss", 0).Err
			return errors.New("secret service: prompt timed out")
		}
	}
}

func (sc *ssConn) unlock(paths []dbus.ObjectPath) error {
	if len(paths) == 0 {
		return nil
	}
	var unlocked []dbus.ObjectPath
	var p dbus.ObjectPath
	if err := sc.svc().Call(ssService+".Unlock", 0, paths).Store(&unlocked, &p); err != nil {
		return fmt.Errorf("secret service unlock: %w", err)
	}
	return sc.prompt(p)
}

// collection returns the default collection, unlocked.
func (sc *ssConn) collection() (dbus.ObjectPath, error) {
	var col dbus.ObjectPath
	if err := sc.svc().Call(ssService+".ReadAlias", 0, "default").Store(&col); err != nil {
		return "", fmt.Errorf("secret service: default collection: %w", err)
	}
	if col == "/" || col == "" {
		col = "/org/freedesktop/secrets/collection/login"
	}
	locked, err := getProp(sc.c.Object(ssDest, col), ssCollection, "Locked")
	if err != nil {
		return "", fmt.Errorf("secret service: collection %s: %w", col, err)
	}
	if b, _ := locked.Value().(bool); b {
		if err := sc.unlock([]dbus.ObjectPath{col}); err != nil {
			return "", err
		}
	}
	return col, nil
}

// search returns all items matching attrs, unlocking locked ones.
func (sc *ssConn) search(attrs map[string]string) ([]dbus.ObjectPath, error) {
	var unlocked, locked []dbus.ObjectPath
	if err := sc.svc().Call(ssService+".SearchItems", 0, attrs).Store(&unlocked, &locked); err != nil {
		return nil, fmt.Errorf("secret service search: %w", err)
	}
	if len(locked) > 0 {
		if err := sc.unlock(locked); err != nil {
			return unlocked, err
		}
		unlocked = append(unlocked, locked...)
	}
	return unlocked, nil
}

func (s SecretService) attrs(key string) map[string]string {
	return map[string]string{"application": s.app(), "key": key}
}

// Put stores val under key, replacing any existing value.
func (s SecretService) Put(key, val string) error {
	sc, err := s.open()
	if err != nil {
		return err
	}
	defer sc.close()
	col, err := sc.collection()
	if err != nil {
		return err
	}
	props := map[string]dbus.Variant{
		ssItem + ".Label":      dbus.MakeVariant("Lazarus: " + key),
		ssItem + ".Attributes": dbus.MakeVariant(s.attrs(key)),
	}
	sec := secret{Session: sc.session, Parameters: []byte{}, Value: []byte(val), ContentType: "text/plain; charset=utf8"}
	var item, p dbus.ObjectPath
	if err := sc.c.Object(ssDest, col).Call(ssCollection+".CreateItem", 0, props, sec, true).Store(&item, &p); err != nil {
		return fmt.Errorf("secret service put %q: %w", key, err)
	}
	return sc.prompt(p)
}

// Get returns the value stored under key. A missing key returns an error matching os.ErrNotExist.
func (s SecretService) Get(key string) (string, error) {
	sc, err := s.open()
	if err != nil {
		return "", err
	}
	defer sc.close()
	items, err := sc.search(s.attrs(key))
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", fmt.Errorf("secret %q: %w", key, os.ErrNotExist)
	}
	var sec secret
	if err := sc.c.Object(ssDest, items[0]).Call(ssItem+".GetSecret", 0, sc.session).Store(&sec); err != nil {
		return "", fmt.Errorf("secret service get %q: %w", key, err)
	}
	return string(sec.Value), nil
}

// Delete removes key. Deleting a missing key is not an error.
func (s SecretService) Delete(key string) error {
	sc, err := s.open()
	if err != nil {
		return err
	}
	defer sc.close()
	items, err := sc.search(s.attrs(key))
	if err != nil {
		return err
	}
	var errs []error
	for _, it := range items {
		var p dbus.ObjectPath
		if err := sc.c.Object(ssDest, it).Call(ssItem+".Delete", 0).Store(&p); err != nil {
			errs = append(errs, fmt.Errorf("secret service delete %q: %w", key, err))
			continue
		}
		if err := sc.prompt(p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// List returns the keys stored by this application that start with prefix, sorted.
func (s SecretService) List(prefix string) ([]string, error) {
	sc, err := s.open()
	if err != nil {
		return nil, err
	}
	defer sc.close()
	items, err := sc.search(map[string]string{"application": s.app()})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var keys []string
	for _, it := range items {
		v, err := getProp(sc.c.Object(ssDest, it), ssItem, "Attributes")
		if err != nil {
			continue
		}
		a, _ := v.Value().(map[string]string)
		k := a["key"]
		if k != "" && strings.HasPrefix(k, prefix) && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}
