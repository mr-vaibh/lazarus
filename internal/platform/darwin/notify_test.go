//go:build darwin

package darwin

import (
	"os"
	"strings"
	"testing"
)

func TestNotifyArgs(t *testing.T) {
	evil := `"; do shell script "touch /tmp/pwned" --`
	args := NotifyArgs(evil, "-e body")
	n := len(args)
	if args[n-2] != evil || args[n-1] != "-e body" || args[n-3] != "lazarus" {
		t.Fatalf("user text must be passed verbatim as argv: %q", args)
	}
	script := strings.Join(args[:n-3], " ")
	if strings.Contains(script, "pwned") {
		t.Fatal("user text leaked into script")
	}
}

func TestNotifyLive(t *testing.T) {
	if os.Getenv("LAZARUS_TEST_NOTIFY") != "1" {
		t.Skip("set LAZARUS_TEST_NOTIFY=1 to show a real notification")
	}
	if err := (Notifier{}).Notify(`Lazarus "test"`, `body with 'quotes' and \ backslash`); err != nil {
		t.Fatal(err)
	}
}
