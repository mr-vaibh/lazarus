// Package iterm2 is the iTerm2 terminal adapter. It talks to iTerm2's API server (protobuf
// over a WebSocket on a Unix socket) and is only used by the daemon and the CLI, never by the
// hook fast path.
package iterm2

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb"
)

const (
	// Subprotocol is the WebSocket subprotocol iTerm2 requires.
	Subprotocol = "api.iterm2.com"
	// LibraryVersion is sent as x-iterm2-library-version. iTerm2 only enforces a minimum for
	// "python" (0.24), so we claim the Python library version this protocol matches.
	LibraryVersion = "python 2.13"
	// DefaultTimeout bounds each call whose context has no deadline.
	DefaultTimeout = 2 * time.Second
	// cookieTimeout bounds the AppleScript cookie request. It is longer than DefaultTimeout
	// because the first request may show a macOS Automation prompt.
	cookieTimeout = 60 * time.Second
)

// ErrUnauthorized means iTerm2 rejected the connection (bad or used cookie, or the user denied access).
var ErrUnauthorized = errors.New("iterm2: API access not authorized")

// ErrClosed is returned by calls on a closed or dropped connection.
var ErrClosed = errors.New("iterm2: connection closed")

// DefaultSocketPath is iTerm2's API socket.
func DefaultSocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Application Support", "iTerm2", "private", "socket")
}

// CookieFunc returns a fresh single-use cookie and key.
type CookieFunc func(ctx context.Context, appName string) (cookie, key string, err error)

// OsascriptCookie asks iTerm2 for a cookie through AppleScript. It must only be called when
// iTerm2 is running (tell application would launch it otherwise).
func OsascriptCookie(ctx context.Context, appName string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, cookieTimeout)
	defer cancel()
	script := fmt.Sprintf(`tell application "iTerm2" to request cookie and key for app named %q`, appName)
	out, err := exec.CommandContext(ctx, "osascript", "-e", script).CombinedOutput()
	if err != nil {
		return "", "", fmt.Errorf("iterm2: cookie request via osascript: %w: %s", err, strings.TrimSpace(string(out)))
	}
	f := strings.Fields(strings.TrimSpace(string(out)))
	switch len(f) {
	case 1:
		return f[0], "", nil
	case 2:
		return f[0], f[1], nil
	}
	return "", "", fmt.Errorf("iterm2: unexpected cookie reply %q", strings.TrimSpace(string(out)))
}

// DialOptions configures Dial.
type DialOptions struct {
	SocketPath string     // default DefaultSocketPath()
	AppName    string     // default "Lazarus"
	Cookie     CookieFunc // default: ITERM2_COOKIE/ITERM2_KEY env once, else OsascriptCookie
}

// Conn is one authenticated API connection. It is safe for concurrent use.
type Conn struct {
	ws *wsConn

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan *pb.ServerOriginatedMessage
	subs    map[int]func(*pb.Notification)
	subID   int
	record  func(req *pb.ClientOriginatedMessage, resp *pb.ServerOriginatedMessage)

	done chan struct{}
	err  error // why the connection ended; set before done is closed

	ProtocolVersion string // X-iTerm2-Protocol-Version from the handshake
}

// Dial connects and authenticates. A fresh cookie is fetched for every connection.
func Dial(ctx context.Context, o DialOptions) (*Conn, error) {
	if o.SocketPath == "" {
		o.SocketPath = DefaultSocketPath()
	}
	if o.AppName == "" {
		o.AppName = "Lazarus"
	}
	// Never run AppleScript unless iTerm2 is listening: `tell application` would launch it.
	if err := probeSocket(ctx, o.SocketPath); err != nil {
		return nil, err
	}
	if o.Cookie != nil {
		cookie, key, err := o.Cookie(ctx, o.AppName)
		if err != nil {
			return nil, err
		}
		return dialWith(ctx, o, cookie, key)
	}
	if ck := os.Getenv("ITERM2_COOKIE"); ck != "" {
		c, err := dialWith(ctx, o, ck, os.Getenv("ITERM2_KEY"))
		if err == nil || !errors.Is(err, ErrUnauthorized) {
			return c, err
		}
	}
	cookie, key, err := OsascriptCookie(ctx, o.AppName)
	if err != nil {
		return nil, err
	}
	return dialWith(ctx, o, cookie, key)
}

func probeSocket(ctx context.Context, path string) error {
	var d net.Dialer
	pctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	nc, err := d.DialContext(pctx, "unix", path)
	if err != nil {
		return fmt.Errorf("iterm2: API socket not reachable (is iTerm2 running with the Python API enabled?): %w", err)
	}
	return nc.Close()
}

func dialWith(ctx context.Context, o DialOptions, cookie, key string) (*Conn, error) {
	h := [][2]string{
		{"Origin", "ws://localhost/"},
		{"x-iterm2-library-version", LibraryVersion},
		{"x-iterm2-advisory-name", o.AppName},
		{"x-iterm2-disable-auth-ui", "true"},
	}
	if cookie != "" {
		h = append(h, [2]string{"x-iterm2-cookie", cookie})
	}
	if key != "" {
		h = append(h, [2]string{"x-iterm2-key", key})
	}
	dctx, cancel := context.WithTimeout(ctx, 2*DefaultTimeout)
	defer cancel()
	ws, resp, err := wsDial(dctx, o.SocketPath, h, Subprotocol)
	if err != nil {
		var he *handshakeError
		if errors.As(err, &he) {
			switch he.Status {
			case 401:
				return nil, fmt.Errorf("%w (HTTP 401): %v", ErrUnauthorized, err)
			case 406:
				return nil, fmt.Errorf("iterm2: library version %q rejected (HTTP 406): %w", LibraryVersion, err)
			}
		}
		return nil, fmt.Errorf("iterm2: websocket dial: %w", err)
	}
	c := &Conn{
		ws:              ws,
		pending:         map[int64]chan *pb.ServerOriginatedMessage{},
		subs:            map[int]func(*pb.Notification){},
		done:            make(chan struct{}),
		ProtocolVersion: resp["x-iterm2-protocol-version"],
	}
	go c.readLoop()
	return c, nil
}

func (c *Conn) readLoop() {
	var err error
	defer func() { c.ws.closeNow(); c.shutdown(err) }()
	for {
		var typ byte
		var b []byte
		typ, b, err = c.ws.readMessage()
		if err != nil {
			return
		}
		if typ != opBinary {
			continue
		}
		m := &pb.ServerOriginatedMessage{}
		if uerr := proto.Unmarshal(b, m); uerr != nil {
			continue // ignore garbage, keep the connection
		}
		if n := m.GetNotification(); n != nil {
			c.mu.Lock()
			fns := make([]func(*pb.Notification), 0, len(c.subs))
			for _, f := range c.subs {
				fns = append(fns, f)
			}
			c.mu.Unlock()
			for _, f := range fns {
				f(n)
			}
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[m.GetId()]
		delete(c.pending, m.GetId())
		c.mu.Unlock()
		if ok {
			ch <- m // buffered, never blocks
		}
	}
}

func (c *Conn) shutdown(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return
	default:
	}
	if err == nil {
		err = ErrClosed
	}
	c.err = fmt.Errorf("%w: %v", ErrClosed, err)
	close(c.done)
}

// Done is closed when the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err says why the connection ended (nil while it is open).
func (c *Conn) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Close closes the connection.
func (c *Conn) Close() error {
	already := c.Err() != nil
	err := c.ws.close()
	<-c.done
	if already {
		return nil
	}
	return err
}

// Subscribe registers fn for every notification. fn runs on the reader goroutine and must not block.
func (c *Conn) Subscribe(fn func(*pb.Notification)) (unsubscribe func()) {
	c.mu.Lock()
	c.subID++
	id := c.subID
	c.subs[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.subs, id)
		c.mu.Unlock()
	}
}

func (c *Conn) setRecorder(f func(*pb.ClientOriginatedMessage, *pb.ServerOriginatedMessage)) {
	c.mu.Lock()
	c.record = f
	c.mu.Unlock()
}

// Call sends one request and waits for its response. A context without a deadline gets DefaultTimeout.
func (c *Conn) Call(ctx context.Context, req *pb.ClientOriginatedMessage) (*pb.ServerOriginatedMessage, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	ch := make(chan *pb.ServerOriginatedMessage, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return nil, c.err
	default:
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	rec := c.record
	c.mu.Unlock()
	drop := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}

	msg := proto.Clone(req).(*pb.ClientOriginatedMessage)
	msg.Id = proto.Int64(id)
	b, err := proto.Marshal(msg)
	if err != nil {
		drop()
		return nil, fmt.Errorf("iterm2: marshal request: %w", err)
	}
	if err = c.ws.writeMessage(ctx, opBinary, b); err != nil {
		drop()
		return nil, fmt.Errorf("iterm2: write: %w", err)
	}
	select {
	case m := <-ch:
		if rec != nil {
			rec(req, m)
		}
		if e, ok := m.GetSubmessage().(*pb.ServerOriginatedMessage_Error); ok {
			return m, fmt.Errorf("iterm2: server error: %s", e.Error)
		}
		return m, nil
	case <-c.done:
		drop()
		return nil, c.err
	case <-ctx.Done():
		drop()
		return nil, fmt.Errorf("iterm2: waiting for response: %w", ctx.Err())
	}
}
