// Package kitty implements ports.Terminal and ports.ScrollReader for kitty through its
// remote-control socket, spoken directly from Go (no `kitty @` subprocesses).
//
// Wire protocol (https://sw.kovidgoyal.net/kitty/rc_protocol/): the request is
// ESC P @kitty-cmd <JSON> ESC \ with {"cmd", "version", "no_response", "payload"}; the reply
// uses the same framing around {"ok": bool, "data": ..., "error": "...", "tb": "..."}.
// "data" is command specific; for `ls` it is a string that itself holds JSON.
package kitty

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	reqPrefix = "\x1bP@kitty-cmd"
	reqSuffix = "\x1b\\"
	// DefaultTimeout bounds one remote-control round trip.
	DefaultTimeout = 5 * time.Second
	maxReply       = 64 << 20
)

// protoVersion is the client version sent with every command. kitty only uses it to
// reject clients that are too old; 0.26 is the oldest version with every field used here.
var protoVersion = []int{0, 26, 0}

// dialAddr turns a kitty address (unix:/path, unix:@abstract, tcp:host:port, or a bare
// path) into a network and address for net.Dial.
func dialAddr(addr string) (string, string, error) {
	switch {
	case strings.HasPrefix(addr, "unix:"):
		return "unix", strings.TrimPrefix(addr, "unix:"), nil
	case strings.HasPrefix(addr, "tcp:"):
		return "tcp", strings.TrimPrefix(addr, "tcp:"), nil
	case strings.HasPrefix(addr, "fd:"):
		return "", "", fmt.Errorf("kitty: fd: addresses are only usable by kitty's own children")
	case addr == "":
		return "", "", errors.New("kitty: no remote-control socket (set listen_on in kitty.conf)")
	}
	return "unix", addr, nil
}

// SocketPath returns the filesystem path of a unix address, or "" (abstract/tcp).
func SocketPath(addr string) string {
	n, a, err := dialAddr(addr)
	if err != nil || n != "unix" || strings.HasPrefix(a, "@") {
		return ""
	}
	return a
}

type request struct {
	Cmd        string `json:"cmd"`
	Version    []int  `json:"version"`
	NoResponse bool   `json:"no_response"`
	Payload    any    `json:"payload,omitempty"`
}

type response struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
	TB    string          `json:"tb,omitempty"`
}

// Encode frames one command.
func Encode(cmd string, payload any) ([]byte, error) {
	b, err := json.Marshal(request{Cmd: cmd, Version: protoVersion, Payload: payload})
	if err != nil {
		return nil, err
	}
	return append(append([]byte(reqPrefix), b...), reqSuffix...), nil
}

// readFrame reads one ESC P @kitty-cmd ... ESC \ frame and returns its JSON.
func readFrame(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\\')
		buf = append(buf, chunk...)
		if len(buf) > maxReply {
			return nil, errors.New("kitty: reply too large")
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
		if err == nil && len(buf) >= 2 && buf[len(buf)-2] == 0x1b {
			break
		}
	}
	i := bytes.Index(buf, []byte(reqPrefix))
	if i < 0 {
		return nil, fmt.Errorf("kitty: unexpected reply %q", clip(buf))
	}
	return buf[i+len(reqPrefix) : len(buf)-2], nil
}

func clip(b []byte) string {
	if len(b) > 80 {
		return string(b[:80]) + "…"
	}
	return string(b)
}

// call sends one command on a fresh connection and returns the reply's data.
func call(ctx context.Context, addr, cmd string, payload any) (json.RawMessage, error) {
	network, a, err := dialAddr(addr)
	if err != nil {
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, network, a)
	if err != nil {
		return nil, fmt.Errorf("kitty: connect %s: %w", addr, err)
	}
	defer func() { _ = c.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	frame, err := Encode(cmd, payload)
	if err != nil {
		return nil, err
	}
	if _, err := c.Write(frame); err != nil {
		return nil, fmt.Errorf("kitty %s: write: %w", cmd, err)
	}
	js, err := readFrame(bufio.NewReaderSize(c, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("kitty %s: read: %w", cmd, err)
	}
	var r response
	if err := json.Unmarshal(js, &r); err != nil {
		return nil, fmt.Errorf("kitty %s: decode reply: %w", cmd, err)
	}
	if !r.OK {
		msg := r.Error
		if msg == "" {
			msg = "command failed"
		}
		return nil, fmt.Errorf("kitty %s: %s", cmd, strings.TrimSpace(msg))
	}
	return r.Data, nil
}

// dataString returns data as a string (kitty returns most data as JSON strings).
func dataString(d json.RawMessage) string {
	var s string
	if json.Unmarshal(d, &s) == nil {
		return s
	}
	return string(d)
}

// ---------------------------------------------------------------- socket discovery

// ConfigDir returns kitty's config directory ($KITTY_CONFIG_DIRECTORY, else
// $XDG_CONFIG_HOME/kitty, else ~/.config/kitty).
func ConfigDir() string {
	if d := os.Getenv("KITTY_CONFIG_DIRECTORY"); d != "" {
		return d
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "kitty")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".config", "kitty")
}

// ListenOnFromConfig returns the last listen_on value of kitty.conf (and files it
// includes directly), or "".
func ListenOnFromConfig(confPath string) string {
	return listenOn(confPath, 0)
}

func listenOn(p string, depth int) string {
	b, err := os.ReadFile(p) // #nosec G304 -- kitty config
	if err != nil || depth > 4 {
		return ""
	}
	val := ""
	for _, ln := range strings.Split(string(b), "\n") {
		f := strings.Fields(ln)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		switch f[0] {
		case "listen_on":
			val = strings.Join(f[1:], " ")
		case "include":
			inc := os.ExpandEnv(strings.Join(f[1:], " "))
			if !filepath.IsAbs(inc) {
				inc = filepath.Join(filepath.Dir(p), inc)
			}
			if v := listenOn(inc, depth+1); v != "" {
				val = v
			}
		}
	}
	return val
}

// Candidates expands a configured listen_on value into the socket paths of running kitty
// instances: kitty replaces {kitty_pid} with its pid, or appends "-<pid>" when the
// placeholder is absent. Newest socket first. Abstract sockets cannot be discovered.
func Candidates(listen string) []string {
	if listen == "" || listen == "none" {
		return nil
	}
	n, a, err := dialAddr(os.ExpandEnv(listen))
	if err != nil || n != "unix" || strings.HasPrefix(a, "@") {
		return nil
	}
	if strings.HasPrefix(a, "~/") {
		h, _ := os.UserHomeDir()
		a = filepath.Join(h, a[2:])
	}
	pat := a + "-*"
	if strings.Contains(a, "{kitty_pid}") {
		pat = strings.ReplaceAll(a, "{kitty_pid}", "*")
	}
	ms, _ := filepath.Glob(pat)
	type st struct {
		p string
		t time.Time
	}
	var out []st
	for _, m := range ms {
		fi, err := os.Stat(m)
		if err == nil && fi.Mode()&os.ModeSocket != 0 {
			out = append(out, st{m, fi.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].t.After(out[j].t) })
	res := make([]string, len(out))
	for i, s := range out {
		res[i] = "unix:" + s.p
	}
	return res
}

// WatchPath is the path whose changes mean a kitty instance may have started: the socket
// itself for a fixed address, else the directory kitty creates its sockets in.
func WatchPath(listen string) string {
	n, a, err := dialAddr(os.ExpandEnv(listen))
	if err != nil || n != "unix" || strings.HasPrefix(a, "@") {
		return ""
	}
	return filepath.Dir(a)
}
