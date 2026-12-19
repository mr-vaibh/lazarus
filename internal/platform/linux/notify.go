//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/godbus/dbus/v5"
)

// Notifier shows desktop notifications through org.freedesktop.Notifications on the
// session bus, falling back to notify-send.
type Notifier struct {
	// AppName is the application name shown; default "Lazarus".
	AppName string
}

func (n Notifier) app() string {
	if n.AppName == "" {
		return "Lazarus"
	}
	return n.AppName
}

// Notify shows a notification. It fails only if both D-Bus and notify-send fail.
func (n Notifier) Notify(title, body string) error {
	derr := n.notifyDBus(title, body)
	if derr == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "notify-send", "-a", n.app(), "--", title, body).CombinedOutput() // #nosec G204 -- text via argv
	if err != nil {
		return errors.Join(derr, fmt.Errorf("notify-send: %w (%s)", err, out))
	}
	return nil
}

func (n Notifier) notifyDBus(title, body string) error {
	c, err := sessionBus()
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	var id uint32
	err = c.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications").CallWithContext(ctx,
		"org.freedesktop.Notifications.Notify", 0,
		n.app(), uint32(0), "", title, body, []string{}, map[string]dbus.Variant{}, int32(-1)).Store(&id)
	if err != nil {
		return fmt.Errorf("notifications: %w", err)
	}
	return nil
}
