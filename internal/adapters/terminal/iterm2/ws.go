package iterm2

// A minimal RFC 6455 WebSocket client (and the frame layer, reused by the test server).
// It exists so the lazarus binary does not link net/http → crypto/tls → crypto/x509, which on
// macOS loads Security.framework at every exec and blows the hook's start-up budget.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA

	wsGUID         = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsDefaultLimit = 256 << 20
)

// errWSClosed is returned by readMessage after a close frame (wraps io.EOF).
var errWSClosed = fmt.Errorf("websocket closed by peer: %w", io.EOF)

// handshakeError carries a non-101 HTTP status from the upgrade.
type handshakeError struct {
	Status int
	Line   string
}

func (e *handshakeError) Error() string { return "websocket handshake: " + e.Line }

// wsConn is one WebSocket connection. readMessage must be called from one goroutine at a time;
// writes are serialized internally.
type wsConn struct {
	nc        net.Conn
	br        *bufio.Reader
	client    bool // clients mask their frames
	readLimit int64

	wmu       sync.Mutex
	closeOnce sync.Once
	closed    chan struct{}
}

func newWSConn(nc net.Conn, br *bufio.Reader, client bool) *wsConn {
	if br == nil {
		br = bufio.NewReader(nc)
	}
	return &wsConn{nc: nc, br: br, client: client, readLimit: wsDefaultLimit, closed: make(chan struct{})}
}

// acceptKey is Sec-WebSocket-Accept for a Sec-WebSocket-Key.
func acceptKey(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// watchCtx makes blocking I/O on nc fail when ctx is cancelled, by moving the given deadline
// into the past. It returns a stop function that must be called when the I/O is done; after it
// returns the deadline has been cleared and will not be touched again.
func watchCtx(ctx context.Context, setDeadline func(time.Time) error) (stop func()) {
	var mu sync.Mutex
	finished := false
	if d, ok := ctx.Deadline(); ok {
		_ = setDeadline(d)
	}
	cancel := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if !finished {
			_ = setDeadline(time.Unix(1, 0))
		}
	})
	return func() {
		cancel()
		mu.Lock()
		finished = true
		_ = setDeadline(time.Time{})
		mu.Unlock()
	}
}

// wsDial opens a client WebSocket over the Unix socket at path with GET / and the given extra
// headers (name, value pairs). It returns the response headers (lower-cased names).
func wsDial(ctx context.Context, path string, headers [][2]string, subprotocol string) (*wsConn, map[string]string, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, nil, err
	}
	stop := watchCtx(ctx, nc.SetDeadline)
	c, resp, err := handshake(nc, headers, subprotocol)
	stop()
	if err != nil {
		_ = nc.Close()
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("%w (%v)", ctx.Err(), err)
		}
		return nil, nil, err
	}
	return c, resp, nil
}

func handshake(nc net.Conn, headers [][2]string, subprotocol string) (*wsConn, map[string]string, error) {
	var kb [16]byte
	if _, err := rand.Read(kb[:]); err != nil {
		return nil, nil, err
	}
	key := base64.StdEncoding.EncodeToString(kb[:])
	var b strings.Builder
	b.WriteString("GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n")
	b.WriteString("Sec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n")
	if subprotocol != "" {
		b.WriteString("Sec-WebSocket-Protocol: " + subprotocol + "\r\n")
	}
	for _, h := range headers {
		if strings.ContainsAny(h[0]+h[1], "\r\n") {
			return nil, nil, fmt.Errorf("websocket: invalid header %q", h[0])
		}
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(nc, b.String()); err != nil {
		return nil, nil, fmt.Errorf("websocket: write upgrade: %w", err)
	}

	br := bufio.NewReader(nc)
	status, err := br.ReadString('\n')
	if err != nil {
		return nil, nil, fmt.Errorf("websocket: read status: %w", err)
	}
	status = strings.TrimRight(status, "\r\n")
	f := strings.SplitN(status, " ", 3)
	if len(f) < 2 || !strings.HasPrefix(f[0], "HTTP/1.") {
		return nil, nil, fmt.Errorf("websocket: bad status line %q", status)
	}
	code, err := strconv.Atoi(f[1])
	if err != nil {
		return nil, nil, fmt.Errorf("websocket: bad status line %q", status)
	}
	resp := map[string]string{}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, nil, fmt.Errorf("websocket: read headers: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			resp[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
		if len(resp) > 100 {
			return nil, nil, errors.New("websocket: too many response headers")
		}
	}
	if code != 101 {
		return nil, resp, &handshakeError{Status: code, Line: status}
	}
	if !strings.EqualFold(resp["upgrade"], "websocket") || !strings.Contains(strings.ToLower(resp["connection"]), "upgrade") {
		return nil, nil, errors.New("websocket: server did not upgrade")
	}
	if resp["sec-websocket-accept"] != acceptKey(key) {
		return nil, nil, errors.New("websocket: bad Sec-WebSocket-Accept")
	}
	if subprotocol != "" && !strings.EqualFold(resp["sec-websocket-protocol"], subprotocol) {
		return nil, nil, fmt.Errorf("websocket: server chose subprotocol %q", resp["sec-websocket-protocol"])
	}
	return newWSConn(nc, br, true), resp, nil
}

// writeFrame writes one complete frame.
func (c *wsConn) writeFrame(ctx context.Context, op byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	select {
	case <-c.closed:
		return net.ErrClosed
	default:
	}
	stop := watchCtx(ctx, c.nc.SetWriteDeadline)
	defer stop()
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|op)
	var mbit byte
	if c.client {
		mbit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, mbit|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, mbit|126)
		hdr = binary.BigEndian.AppendUint16(hdr, uint16(n))
	default:
		hdr = append(hdr, mbit|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	buf := payload
	if c.client {
		var mk [4]byte
		binary.LittleEndian.PutUint32(mk[:], mrand.Uint32())
		hdr = append(hdr, mk[:]...)
		buf = make([]byte, n)
		for i := range payload {
			buf[i] = payload[i] ^ mk[i&3]
		}
	}
	if _, err := c.nc.Write(append(hdr, buf...)); err != nil {
		// A partial frame may be on the wire: the stream is unusable now.
		c.closeNow()
		if ctx.Err() != nil {
			return fmt.Errorf("%w (%v)", ctx.Err(), err)
		}
		if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
			return fmt.Errorf("%w (%v)", context.DeadlineExceeded, err)
		}
		return err
	}
	return nil
}

// writeMessage sends one binary (or text) message as a single frame.
func (c *wsConn) writeMessage(ctx context.Context, op byte, p []byte) error {
	return c.writeFrame(ctx, op, p)
}

// readFrame reads one frame header and payload.
func (c *wsConn) readFrame() (fin bool, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin, op = h[0]&0x80 != 0, h[0]&0x0F
	if h[0]&0x70 != 0 {
		return false, 0, nil, errors.New("websocket: reserved bits set")
	}
	masked := h[1]&0x80 != 0
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if op >= 0x8 && (n > 125 || !fin) {
		return false, 0, nil, errors.New("websocket: bad control frame")
	}
	if n > uint64(c.readLimit) {
		return false, 0, nil, fmt.Errorf("websocket: frame of %d bytes exceeds read limit", n)
	}
	var mk [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mk[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mk[i&3]
		}
	}
	return
}

// readMessage returns the next data message, reassembling fragments and answering pings.
// A close frame is answered and reported as errWSClosed.
func (c *wsConn) readMessage() (op byte, msg []byte, err error) {
	var cur []byte
	var curOp byte
	inMsg := false
	for {
		fin, fop, p, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch fop {
		case opPing:
			if err := c.writeFrame(context.Background(), opPong, p); err != nil {
				return 0, nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			code := []byte{0x03, 0xE8} // 1000
			if len(p) >= 2 {
				code = p[:2]
			}
			_ = c.writeFrame(context.Background(), opClose, code)
			c.closeNow()
			return 0, nil, errWSClosed
		case opText, opBinary:
			if inMsg {
				return 0, nil, errors.New("websocket: new message inside a fragmented one")
			}
			curOp, cur, inMsg = fop, p, true
		case opContinuation:
			if !inMsg {
				return 0, nil, errors.New("websocket: unexpected continuation frame")
			}
			if int64(len(cur))+int64(len(p)) > c.readLimit {
				return 0, nil, errors.New("websocket: message exceeds read limit")
			}
			cur = append(cur, p...)
		default:
			return 0, nil, fmt.Errorf("websocket: unknown opcode %d", fop)
		}
		if fin {
			return curOp, cur, nil
		}
	}
}

// close sends a normal close frame (best effort, bounded) and closes the socket.
func (c *wsConn) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	err := c.writeFrame(ctx, opClose, []byte{0x03, 0xE8})
	c.closeNow()
	return err
}

// closeNow closes the socket without a close handshake.
func (c *wsConn) closeNow() {
	c.closeOnce.Do(func() {
		close(c.closed)
		_ = c.nc.Close()
	})
}
