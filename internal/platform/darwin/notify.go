//go:build darwin

package darwin

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// Notifier shows macOS notifications through osascript.
type Notifier struct{}

// notifyScript reads the title and body from argv, so no user text is ever parsed as
// AppleScript. argv item 1 is a fixed placeholder that stops osascript option parsing.
var notifyScript = []string{
	"-e", "on run argv",
	"-e", "display notification (item 3 of argv) with title (item 2 of argv)",
	"-e", "end run",
}

// NotifyArgs returns the osascript argument list for a notification (exported for tests).
func NotifyArgs(title, body string) []string {
	args := append([]string{}, notifyScript...)
	return append(args, "lazarus", title, body)
}

// Notify shows a desktop notification with the given title and body.
func (Notifier) Notify(title, body string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", NotifyArgs(title, body)...).CombinedOutput() // #nosec G204 -- fixed binary, text via argv
	if err != nil {
		return fmt.Errorf("osascript notification: %w (%s)", err, out)
	}
	return nil
}
