package iterm2

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb"
)

// fixturePair is one recorded request (without id) and its response.
type fixturePair struct {
	Req  *pb.ClientOriginatedMessage
	Resp *pb.ServerOriginatedMessage
}

type fixtureLine struct {
	Req  json.RawMessage `json:"req"`
	Resp json.RawMessage `json:"resp"`
}

func marshalFixtures(ps []fixturePair) ([]byte, error) {
	var buf bytes.Buffer
	mo := protojson.MarshalOptions{}
	for _, p := range ps {
		req := proto.Clone(p.Req).(*pb.ClientOriginatedMessage)
		resp := proto.Clone(p.Resp).(*pb.ServerOriginatedMessage)
		req.Id, resp.Id = nil, nil
		rb, err := mo.Marshal(req)
		if err != nil {
			return nil, err
		}
		sb, err := mo.Marshal(resp)
		if err != nil {
			return nil, err
		}
		// protojson output is deliberately unstable in whitespace; compact it.
		var l bytes.Buffer
		line, _ := json.Marshal(fixtureLine{Req: compact(rb), Resp: compact(sb)})
		l.Write(line)
		buf.Write(l.Bytes())
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func compact(b []byte) json.RawMessage {
	var out bytes.Buffer
	if json.Compact(&out, b) != nil {
		return b
	}
	return out.Bytes()
}

func loadFixtures(t *testing.T, name string) []fixturePair {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []fixturePair
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var l fixtureLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		p := fixturePair{Req: &pb.ClientOriginatedMessage{}, Resp: &pb.ServerOriginatedMessage{}}
		if err := protojson.Unmarshal(l.Req, p.Req); err != nil {
			t.Fatal(err)
		}
		if err := protojson.Unmarshal(l.Resp, p.Resp); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// replay answers requests that equal a recorded request (ids ignored).
func replay(ps []fixturePair) func(*pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
	return func(req *pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
		q := proto.Clone(req).(*pb.ClientOriginatedMessage)
		q.Id = nil
		for _, p := range ps {
			if proto.Equal(p.Req, q) {
				return proto.Clone(p.Resp).(*pb.ServerOriginatedMessage)
			}
		}
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_Error{Error: "no fixture for request"}}
	}
}

// fakeITerm is an in-process iTerm2 API server on a temporary Unix socket.
type fakeITerm struct {
	t      *testing.T
	sock   string
	srv    *httptest.Server
	handle func(*pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage

	mu      sync.Mutex
	ws      *wsConn
	headers http.Header
	reqs    []*pb.ClientOriginatedMessage
	conns   int
	ready   chan struct{}
}

const fakeCookie = "test-cookie"

func newFake(t *testing.T, handle func(*pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage) *fakeITerm {
	t.Helper()
	dir, err := os.MkdirTemp("", "lzit")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeITerm{t: t, sock: filepath.Join(dir, "s"), handle: handle, ready: make(chan struct{}, 10)}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.Listener = ln
	f.srv.Start()
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() { // hijacked connections are not closed by srv.Close
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.ws != nil {
			f.ws.closeNow()
		}
	})
	return f
}

func (f *fakeITerm) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" || r.Header.Get("x-iterm2-library-version") == "" || r.Header.Get("Origin") != "ws://localhost/" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if r.Header.Get("x-iterm2-cookie") != fakeCookie {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	f.headers = r.Header.Clone()
	f.mu.Unlock()
	key := r.Header.Get("Sec-WebSocket-Key")
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" || key == "" ||
		r.Header.Get("Sec-WebSocket-Protocol") != Subprotocol || r.Host != "localhost" {
		http.Error(w, "bad upgrade", http.StatusBadRequest)
		return
	}
	nc, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptKey(key) + "\r\nSec-WebSocket-Protocol: " + Subprotocol + "\r\nX-iTerm2-Protocol-Version: 1.11\r\n\r\n")
	if rw.Flush() != nil {
		nc.Close()
		return
	}
	ws := newWSConn(nc, rw.Reader, false)
	defer ws.closeNow()
	f.mu.Lock()
	f.ws = ws
	f.conns++
	f.mu.Unlock()
	f.ready <- struct{}{}
	ctx := context.Background()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		typ, b, err := ws.readMessage()
		if err != nil {
			return
		}
		if typ != opBinary {
			continue
		}
		req := &pb.ClientOriginatedMessage{}
		if err := proto.Unmarshal(b, req); err != nil {
			continue
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, req)
		f.mu.Unlock()
		wg.Add(1)
		go func() { // concurrent handling: responses may go out of order, like iTerm2's
			defer wg.Done()
			resp := f.handle(req)
			if resp == nil {
				return
			}
			resp.Id = proto.Int64(req.GetId())
			out, _ := proto.Marshal(resp)
			_ = ws.writeMessage(ctx, opBinary, out)
		}()
	}
}

// push sends an unsolicited notification on the current connection.
func (f *fakeITerm) push(n *pb.Notification) {
	f.mu.Lock()
	ws := f.ws
	f.mu.Unlock()
	b, _ := proto.Marshal(&pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_Notification{Notification: n}})
	if err := ws.writeMessage(context.Background(), opBinary, b); err != nil {
		f.t.Errorf("push: %v", err)
	}
}

func (f *fakeITerm) dropConn() {
	f.mu.Lock()
	ws := f.ws
	f.mu.Unlock()
	ws.closeNow()
}

func (f *fakeITerm) snapshotHeaders() (http.Header, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headers, f.conns
}

func (f *fakeITerm) requests() []*pb.ClientOriginatedMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*pb.ClientOriginatedMessage(nil), f.reqs...)
}

func (f *fakeITerm) adapter() *Adapter {
	a := New(Options{SocketPath: f.sock, Cookie: func(context.Context, string) (string, string, error) {
		return fakeCookie, "test-key", nil
	}})
	f.t.Cleanup(func() { _ = a.Close() })
	return a
}

func fmtReq(r *pb.ClientOriginatedMessage) string {
	b, _ := protojson.Marshal(r)
	return fmt.Sprint(string(compact(b)))
}
