package iterm2

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func wsPair(t *testing.T) (client, server *wsConn, serverRaw net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	return newWSConn(a, nil, true), newWSConn(b, nil, false), b
}

func TestWSLengthsAndMasking(t *testing.T) {
	c, s, _ := wsPair(t)
	for _, n := range []int{0, 5, 125, 126, 300, 65535, 65536, 200000} {
		msg := bytes.Repeat([]byte{byte(n)}, n)
		go func() {
			if err := c.writeMessage(context.Background(), opBinary, msg); err != nil {
				t.Error(err)
			}
		}()
		op, got, err := s.readMessage() // server unmasks client frames
		if err != nil || op != opBinary || !bytes.Equal(got, msg) {
			t.Fatalf("len %d: op %d err %v equal %v", n, op, err, bytes.Equal(got, msg))
		}
		go func() { _ = s.writeMessage(context.Background(), opBinary, msg) }()
		if _, got, err := c.readMessage(); err != nil || !bytes.Equal(got, msg) {
			t.Fatalf("server→client len %d: %v", n, err)
		}
	}
}

func TestWSFragmentsPingAndClose(t *testing.T) {
	c, _, raw := wsPair(t)
	go func() {
		w := func(b ...byte) { _, _ = raw.Write(b) }
		w(0x02, 3, 'a', 'b', 'c') // binary, not FIN
		w(0x89, 2, 'h', 'i')      // ping in the middle
		w(0x00, 2, 'd', 'e')      // continuation
		w(0x80, 1, 'f')           // final continuation
		w(0x88, 2, 0x03, 0xE8)    // close 1000
	}()
	pong := make(chan []byte, 2)
	go func() {
		br := bufio.NewReader(raw)
		for i := 0; i < 2; i++ {
			s := newWSConn(raw, br, false)
			_, op, p, err := s.readFrame()
			if err != nil {
				return
			}
			pong <- append([]byte{op}, p...)
		}
	}()
	op, msg, err := c.readMessage()
	if err != nil || op != opBinary || string(msg) != "abcdef" {
		t.Fatalf("got %d %q %v", op, msg, err)
	}
	if p := <-pong; p[0] != opPong || string(p[1:]) != "hi" {
		t.Errorf("pong %v", p)
	}
	if _, _, err := c.readMessage(); !errors.Is(err, io.EOF) {
		t.Errorf("want EOF after close, got %v", err)
	}
	if p := <-pong; p[0] != opClose {
		t.Errorf("close not answered: %v", p)
	}
}

func TestWSReadLimitAndCancelledWrite(t *testing.T) {
	c, _, raw := wsPair(t)
	c.readLimit = 10
	go func() { _, _ = raw.Write([]byte{0x82, 11}) }()
	if _, _, err := c.readMessage(); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("want limit error, got %v", err)
	}
	// Nobody reads the pipe: the write blocks until the context is cancelled.
	c2, _, _ := wsPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c2.writeMessage(ctx, opBinary, []byte("x")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("want deadline, got %v", err)
	}
}

func TestWSHandshakeStatus(t *testing.T) {
	dir, err := os.MkdirTemp("", "lzws")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	replies := []string{
		"HTTP/1.1 406 Not Acceptable\r\n\r\n",
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: wrong\r\n\r\n",
	}
	go func() {
		for _, r := range replies {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			br := bufio.NewReader(nc)
			for {
				l, err := br.ReadString('\n')
				if err != nil || l == "\r\n" {
					break
				}
			}
			_, _ = nc.Write([]byte(r))
			nc.Close()
		}
	}()
	_, _, err = wsDial(context.Background(), sock, nil, Subprotocol)
	var he *handshakeError
	if !errors.As(err, &he) || he.Status != 406 {
		t.Errorf("want 406, got %v", err)
	}
	if _, _, err = wsDial(context.Background(), sock, nil, Subprotocol); err == nil || !strings.Contains(err.Error(), "Accept") {
		t.Errorf("want accept-key error, got %v", err)
	}
	if acceptKey("dGhlIHNhbXBsZSBub25jZQ==") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" { // RFC 6455 §1.3 example
		t.Error("acceptKey")
	}
}
