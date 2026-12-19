//go:build linux

package linux

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

// callTimeout bounds every D-Bus method call.
const callTimeout = 5 * time.Second

// systemBus opens a private connection to the system bus (caller closes it).
func systemBus() (*dbus.Conn, error) {
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("system bus: %w", err)
	}
	return c, nil
}

// sessionBus opens a private connection to the session bus (caller closes it).
func sessionBus() (*dbus.Conn, error) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		if _, err := os.Stat(fmt.Sprintf("/run/user/%d/bus", os.Getuid())); err != nil {
			return nil, errors.New("session bus: DBUS_SESSION_BUS_ADDRESS not set and no /run/user/<uid>/bus")
		}
	}
	c, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("session bus: %w", err)
	}
	return c, nil
}

func getProp(o dbus.BusObject, iface, name string) (dbus.Variant, error) {
	var v dbus.Variant
	err := o.Call("org.freedesktop.DBus.Properties.Get", 0, iface, name).Store(&v)
	return v, err
}

const (
	logindDest  = "org.freedesktop.login1"
	logindPath  = dbus.ObjectPath("/org/freedesktop/login1")
	logindIface = "org.freedesktop.login1.Manager"
)

// logindCan calls a logind Can* method ("yes", "no", "challenge", "na").
func logindCan(c *dbus.Conn, method string) (string, error) {
	var s string
	err := c.Object(logindDest, logindPath).Call(logindIface+"."+method, 0).Store(&s)
	return s, err
}
