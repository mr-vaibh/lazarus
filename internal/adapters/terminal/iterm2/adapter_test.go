package iterm2

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb"
	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/ports"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

func TestSnapshotReplaysRecordedResponses(t *testing.T) {
	fx := loadFixtures(t, "snapshot.jsonl")
	if b, err := marshalFixtures(fx); err != nil || strings.Count(string(b), "\n") != len(fx) {
		t.Fatalf("fixture round trip: %v", err)
	}
	f := newFake(t, replay(fx))
	st, err := f.adapter().Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.MarshalIndent(st, "", "  ")
	want, err := os.ReadFile(filepath.Join("testdata", "snapshot.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != strings.TrimSpace(string(want)) {
		t.Errorf("snapshot mismatch\n got: %s\nwant: %s", got, want)
	}
	// Spot checks on the parts that matter for restore.
	tab := st.Windows[0].Tabs[0]
	s2 := tab.Root.Children[1].Children[0].Session
	if !tab.Root.Vertical || tab.TitleOverride == "" || s2.NameOverride != "lz-named" || s2.TabColor != "#ff8000" || s2.Badge != "LZB" {
		t.Errorf("unexpected snapshot content: %s", got)
	}
	if st.FocusedWindow != st.Windows[0].ID || tab.ActiveSession == "" {
		t.Errorf("focus not captured: %s", got)
	}
	for _, r := range f.requests() {
		if r.GetId() < 1 {
			t.Errorf("request id %d; ids must start at 1", r.GetId())
		}
	}
}

func TestDialHeadersAndAuth(t *testing.T) {
	f := newFake(t, replay(nil))
	a := f.adapter()
	if !a.Available(context.Background()) {
		t.Fatal("fake socket should be available")
	}
	c, err := a.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	<-f.ready
	h, _ := f.snapshotHeaders()
	for k, want := range map[string]string{
		"x-iterm2-library-version": LibraryVersion, "x-iterm2-cookie": fakeCookie, "x-iterm2-key": "test-key",
		"x-iterm2-advisory-name": "Lazarus", "x-iterm2-disable-auth-ui": "true", "Sec-WebSocket-Protocol": Subprotocol,
	} {
		if h.Get(k) != want {
			t.Errorf("header %s = %q, want %q", k, h.Get(k), want)
		}
	}
	// The connection is reused, not redialled (cookies are single-use).
	c2, _ := a.Conn(context.Background())
	if _, n := f.snapshotHeaders(); c2 != c || n != 1 {
		t.Errorf("connection not reused")
	}

	bad := New(Options{SocketPath: f.sock, Cookie: func(context.Context, string) (string, string, error) { return "wrong", "", nil }})
	if _, err := bad.Conn(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("want ErrUnauthorized, got %v", err)
	}
	missing := New(Options{SocketPath: filepath.Join(t.TempDir(), "nope"), Cookie: func(context.Context, string) (string, string, error) {
		t.Error("cookie must not be requested when the socket is missing")
		return "", "", nil
	}})
	if missing.Available(context.Background()) {
		t.Error("missing socket reported available")
	}
	if _, err := missing.Conn(context.Background()); err == nil {
		t.Error("dial to missing socket succeeded")
	}
}

func TestCallsCorrelateOutOfOrderAndTimeOut(t *testing.T) {
	f := newFake(t, func(req *pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
		switch {
		case req.GetListSessionsRequest() != nil:
			time.Sleep(80 * time.Millisecond) // answered after the focus request
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_ListSessionsResponse{ListSessionsResponse: &pb.ListSessionsResponse{
				Windows: []*pb.ListSessionsResponse_Window{{WindowId: proto.String("w")}}}}}
		case req.GetFocusRequest() != nil:
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_FocusResponse{FocusResponse: &pb.FocusResponse{}}}
		}
		return nil // never answered
	})
	c, err := f.adapter().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ls, err := c.ListSessions(context.Background())
		if err != nil || ls.GetWindows()[0].GetWindowId() != "w" {
			t.Errorf("list sessions: %v %v", ls, err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := c.Focus(context.Background()); err != nil {
			t.Errorf("focus: %v", err)
		}
	}()
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.SendText(ctx, "x", "y"); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("want deadline error, got %v", err)
	}
	if c.Err() != nil {
		t.Errorf("timeout must not kill the connection: %v", c.Err())
	}
}

func TestSubscribeRoutesNotifications(t *testing.T) {
	var subs sync.Map
	f := newFake(t, func(req *pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
		if n := req.GetNotificationRequest(); n != nil {
			subs.Store(n.GetNotificationType().String()+"/"+n.GetVariableMonitorRequest().GetName(), n.GetSubscribe())
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_NotificationResponse{NotificationResponse: &pb.NotificationResponse{
				Status: pb.NotificationResponse_OK.Enum()}}}
		}
		return nil
	})
	a := f.adapter()
	evs := make(chan ports.Event, 20)
	done := make(chan error, 1)
	go func() { done <- a.Subscribe(context.Background(), func(e ports.Event) { evs <- e }) }()
	next := func() ports.Event {
		select {
		case e := <-evs:
			return e
		case <-time.After(3 * time.Second):
			t.Fatal("no event")
		}
		return ports.Event{}
	}
	if e := next(); e.Kind != "connected" {
		t.Fatalf("first event %+v", e)
	}
	for _, k := range []string{"NOTIFY_ON_NEW_SESSION/", "NOTIFY_ON_TERMINATE_SESSION/", "NOTIFY_ON_LAYOUT_CHANGE/", "NOTIFY_ON_FOCUS_CHANGE/",
		"NOTIFY_ON_VARIABLE_CHANGE/tab.titleOverrideFormat"} {
		if _, ok := subs.Load(k); !ok {
			t.Errorf("missing subscription %s", k)
		}
	}
	// automatic names and cwd change constantly and are not monitored (they'd wake the daemon)
	for _, k := range []string{"NOTIFY_ON_VARIABLE_CHANGE/autoNameFormat", "NOTIFY_ON_VARIABLE_CHANGE/path"} {
		if _, ok := subs.Load(k); ok {
			t.Errorf("unexpected subscription %s", k)
		}
	}
	f.push(&pb.Notification{NewSessionNotification: &pb.NewSessionNotification{SessionId: proto.String("S1")}})
	f.push(&pb.Notification{VariableChangedNotification: &pb.VariableChangedNotification{Scope: pb.VariableScope_SESSION.Enum(),
		Identifier: proto.String("S1"), Name: proto.String("tab.titleOverrideFormat"), JsonNewValue: proto.String(`"x"`)}})
	f.push(&pb.Notification{TerminateSessionNotification: &pb.TerminateSessionNotification{SessionId: proto.String("S1")}})
	f.push(&pb.Notification{LayoutChangedNotification: &pb.LayoutChangedNotification{}})
	want := []ports.Event{{Kind: "session", Session: "S1"}, {Kind: "title", Session: "S1"}, {Kind: "terminated", Session: "S1"}, {Kind: "layout"}}
	for _, w := range want {
		if e := next(); e != w {
			t.Errorf("event %+v, want %+v", e, w)
		}
	}
	f.dropConn()
	if e := next(); e.Kind != "disconnected" {
		t.Errorf("want disconnected, got %+v", e)
	}
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Errorf("Subscribe returned %v, want ErrClosed", err)
	}
}

func TestScrollReader(t *testing.T) {
	f := newFake(t, func(req *pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
		if g := req.GetGetPropertyRequest(); g != nil && g.GetName() == "number_of_lines" {
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_GetPropertyResponse{GetPropertyResponse: &pb.GetPropertyResponse{
				Status: pb.GetPropertyResponse_OK.Enum(), JsonValue: proto.String(`{"overflow":3,"grid":24,"history":120,"first_visible":99}`)}}}
		}
		if g := req.GetGetBufferRequest(); g != nil {
			soft, hard := pb.LineContents_CONTINUATION_SOFT_EOL.Enum(), pb.LineContents_CONTINUATION_HARD_EOL.Enum()
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_GetBufferResponse{GetBufferResponse: &pb.GetBufferResponse{
				Status: pb.GetBufferResponse_OK.Enum(), Contents: []*pb.LineContents{
					{Text: proto.String("one"), Continuation: hard},
					{Text: proto.String("long-"), Continuation: soft},
					{Text: proto.String("line"), Continuation: hard},
					{Text: proto.String("$ "), Continuation: hard},
					{Text: proto.String(""), Continuation: hard},
				}}}}
		}
		return nil
	})
	a := f.adapter()
	sig, err := a.LineCount(context.Background(), "S1")
	if err != nil || sig != "120:3:99" {
		t.Errorf("LineCount = %q, %v", sig, err)
	}
	got, err := a.Lines(context.Background(), "S1", 2)
	if err != nil || got != "long-line\n$ " {
		t.Errorf("Lines = %q, %v", got, err)
	}
}

func TestHelpers(t *testing.T) {
	if got := shellJoin([]string{"/x y/lazarus", "pane-exec", "it's", "a=b"}); got != `'/x y/lazarus' pane-exec 'it'\''s' a=b` {
		t.Errorf("shellJoin = %s", got)
	}
	col, err := colorJSON("#ff8001")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(col)
	if colorHex(b) != "#ff8001" {
		t.Errorf("colour round trip: %s", b)
	}
	if !jsonTrue(json.RawMessage("1")) || !jsonTrue(json.RawMessage("true")) || jsonTrue(json.RawMessage("0")) {
		t.Error("jsonTrue")
	}
	if iterm2Encode(`a"b\c`) != `"a\"b\\c"` {
		t.Error("iterm2Encode")
	}
	s := &model.TermSession{}
	applySessionVars(s, map[string]any{"profileName": "Default", "autoNameFormat": "Default"})
	if s.NameOverride != "" {
		t.Error("profile-name autoNameFormat is automatic")
	}
	applySessionVars(s, map[string]any{"profileName": "Default", "autoNameFormat": "vim", "terminalIconName": "vim"})
	if s.NameOverride != "" {
		t.Error("program-set icon name is automatic")
	}
	applySessionVars(s, map[string]any{"profileName": "Default", "autoNameFormat": "build box"})
	if s.NameOverride != "build box" {
		t.Error("hand-set name not detected")
	}
}

// ---------------------------------------------------------------- Apply against a simulator

type simNode struct {
	vertical bool
	kids     []*simNode
	sess     string
	w, h     int32
}

type simTab struct {
	id   string
	root *simNode
}

type simWin struct {
	id     string
	tabs   []*simTab
	frame  string
	fullsc bool
}

// sim is a tiny in-memory iTerm2: windows, tabs, split trees and a request log.
type sim struct {
	mu        sync.Mutex
	n         int
	wins      []*simWin
	invokes   []string // receiver + " " + invocation
	profiles  map[string]map[string]string
	activates []*pb.ActivateRequest
	creates   []*pb.ClientOriginatedMessage
}

func (s *sim) next() int { s.n++; return s.n }

func (s *sim) findLeaf(id string) (*simTab, *simNode, int) {
	var walk func(n *simNode) (*simNode, int)
	walk = func(n *simNode) (*simNode, int) {
		for i, k := range n.kids {
			if k.sess == id {
				return n, i
			}
			if p, j := walk(k); p != nil {
				return p, j
			}
		}
		return nil, -1
	}
	for _, w := range s.wins {
		for _, t := range w.tabs {
			if p, i := walk(t.root); p != nil {
				return t, p, i
			}
		}
	}
	return nil, nil, -1
}

func (s *sim) tree(n *simNode) *pb.SplitTreeNode {
	out := &pb.SplitTreeNode{Vertical: proto.Bool(n.vertical)}
	for _, k := range n.kids {
		if k.sess != "" {
			out.Links = append(out.Links, &pb.SplitTreeNode_SplitTreeLink{Child: &pb.SplitTreeNode_SplitTreeLink_Session{Session: &pb.SessionSummary{
				UniqueIdentifier: proto.String(k.sess), GridSize: &pb.Size{Width: proto.Int32(k.w), Height: proto.Int32(k.h)}}}})
		} else {
			out.Links = append(out.Links, &pb.SplitTreeNode_SplitTreeLink{Child: &pb.SplitTreeNode_SplitTreeLink_Node{Node: s.tree(k)}})
		}
	}
	return out
}

// sameShape applies sizes from req to live when the trees match exactly.
func sameShape(live *simNode, req *pb.SplitTreeNode, apply bool) bool {
	if live.vertical != req.GetVertical() || len(live.kids) != len(req.GetLinks()) {
		return false
	}
	for i, k := range live.kids {
		l := req.GetLinks()[i]
		if k.sess != "" {
			if l.GetSession().GetUniqueIdentifier() != k.sess {
				return false
			}
			if apply {
				k.w, k.h = l.GetSession().GetGridSize().GetWidth(), l.GetSession().GetGridSize().GetHeight()
			}
		} else if l.GetNode() == nil || !sameShape(k, l.GetNode(), apply) {
			return false
		}
	}
	return true
}

func (s *sim) handle(req *pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r := req.GetSubmessage().(type) {
	case *pb.ClientOriginatedMessage_CreateTabRequest:
		s.creates = append(s.creates, req)
		cr := r.CreateTabRequest
		if cr.GetProfileName() == "Gone" {
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_CreateTabResponse{CreateTabResponse: &pb.CreateTabResponse{Status: pb.CreateTabResponse_INVALID_PROFILE_NAME.Enum()}}}
		}
		var w *simWin
		if cr.WindowId == nil {
			w = &simWin{id: "pty-W" + strconv.Itoa(s.next())}
			s.wins = append(s.wins, w)
		} else {
			for _, x := range s.wins {
				if x.id == cr.GetWindowId() {
					w = x
				}
			}
			if w == nil {
				return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_CreateTabResponse{CreateTabResponse: &pb.CreateTabResponse{Status: pb.CreateTabResponse_INVALID_WINDOW_ID.Enum()}}}
			}
		}
		tid, sid := s.next(), "S"+strconv.Itoa(s.next())
		w.tabs = append(w.tabs, &simTab{id: strconv.Itoa(tid), root: &simNode{kids: []*simNode{{sess: sid, w: 80, h: 24}}}})
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_CreateTabResponse{CreateTabResponse: &pb.CreateTabResponse{Status: pb.CreateTabResponse_OK.Enum(),
			WindowId: proto.String(w.id), TabId: proto.Int32(int32(tid)), SessionId: proto.String(sid)}}}
	case *pb.ClientOriginatedMessage_SplitPaneRequest:
		s.creates = append(s.creates, req)
		sp := r.SplitPaneRequest
		if sp.GetProfileName() == "Gone" {
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_SplitPaneResponse{SplitPaneResponse: &pb.SplitPaneResponse{Status: pb.SplitPaneResponse_INVALID_PROFILE_NAME.Enum()}}}
		}
		_, parent, i := s.findLeaf(sp.GetSession())
		if parent == nil {
			return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_SplitPaneResponse{SplitPaneResponse: &pb.SplitPaneResponse{Status: pb.SplitPaneResponse_SESSION_NOT_FOUND.Enum()}}}
		}
		vert := sp.GetSplitDirection() == pb.SplitPaneRequest_VERTICAL
		nl := &simNode{sess: "S" + strconv.Itoa(s.next()), w: 40, h: 12}
		if len(parent.kids) == 1 {
			parent.vertical = vert
		}
		if parent.vertical == vert {
			at := i + 1
			if sp.GetBefore() {
				at = i
			}
			parent.kids = append(parent.kids[:at], append([]*simNode{nl}, parent.kids[at:]...)...)
		} else {
			old := parent.kids[i]
			parent.kids[i] = &simNode{vertical: vert, kids: []*simNode{old, nl}}
		}
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_SplitPaneResponse{SplitPaneResponse: &pb.SplitPaneResponse{Status: pb.SplitPaneResponse_OK.Enum(), SessionId: []string{nl.sess}}}}
	case *pb.ClientOriginatedMessage_ListSessionsRequest:
		ls := &pb.ListSessionsResponse{}
		for _, w := range s.wins {
			pw := &pb.ListSessionsResponse_Window{WindowId: proto.String(w.id)}
			for _, t := range w.tabs {
				pw.Tabs = append(pw.Tabs, &pb.ListSessionsResponse_Tab{TabId: proto.String(t.id), Root: s.tree(t.root)})
			}
			ls.Windows = append(ls.Windows, pw)
		}
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_ListSessionsResponse{ListSessionsResponse: ls}}
	case *pb.ClientOriginatedMessage_SetTabLayoutRequest:
		st := pb.SetTabLayoutResponse_BAD_TAB_ID
		for _, w := range s.wins {
			for _, t := range w.tabs {
				if t.id == r.SetTabLayoutRequest.GetTabId() {
					st = pb.SetTabLayoutResponse_WRONG_TREE
					if sameShape(t.root, r.SetTabLayoutRequest.GetRoot(), false) {
						sameShape(t.root, r.SetTabLayoutRequest.GetRoot(), true)
						st = pb.SetTabLayoutResponse_OK
					}
				}
			}
		}
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_SetTabLayoutResponse{SetTabLayoutResponse: &pb.SetTabLayoutResponse{Status: st.Enum()}}}
	case *pb.ClientOriginatedMessage_SetPropertyRequest:
		for _, w := range s.wins {
			if w.id == r.SetPropertyRequest.GetWindowId() {
				switch r.SetPropertyRequest.GetName() {
				case "frame":
					w.frame = r.SetPropertyRequest.GetJsonValue()
				case "fullscreen":
					w.fullsc = r.SetPropertyRequest.GetJsonValue() == "true"
				}
			}
		}
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_SetPropertyResponse{SetPropertyResponse: &pb.SetPropertyResponse{Status: pb.SetPropertyResponse_OK.Enum()}}}
	case *pb.ClientOriginatedMessage_InvokeFunctionRequest:
		s.invokes = append(s.invokes, r.InvokeFunctionRequest.GetMethod().GetReceiver()+" "+r.InvokeFunctionRequest.GetInvocation())
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_InvokeFunctionResponse{InvokeFunctionResponse: &pb.InvokeFunctionResponse{
			Disposition: &pb.InvokeFunctionResponse_Success_{Success: &pb.InvokeFunctionResponse_Success{JsonResult: proto.String("null")}}}}}
	case *pb.ClientOriginatedMessage_GetProfilePropertyRequest:
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_GetProfilePropertyResponse{GetProfilePropertyResponse: &pb.GetProfilePropertyResponse{
			Status: pb.GetProfilePropertyResponse_OK.Enum(), Properties: []*pb.ProfileProperty{{Key: proto.String("Normal Font"), JsonValue: proto.String(`"Menlo-Regular 12"`)}}}}}
	case *pb.ClientOriginatedMessage_SetProfilePropertyRequest:
		sid := r.SetProfilePropertyRequest.GetSession()
		if s.profiles[sid] == nil {
			s.profiles[sid] = map[string]string{}
		}
		for _, as := range r.SetProfilePropertyRequest.GetAssignments() {
			s.profiles[sid][as.GetKey()] = as.GetJsonValue()
		}
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_SetProfilePropertyResponse{SetProfilePropertyResponse: &pb.SetProfilePropertyResponse{Status: pb.SetProfilePropertyResponse_OK.Enum()}}}
	case *pb.ClientOriginatedMessage_ActivateRequest:
		s.activates = append(s.activates, r.ActivateRequest)
		return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_ActivateResponse{ActivateResponse: &pb.ActivateResponse{Status: pb.ActivateResponse_OK.Enum()}}}
	}
	return &pb.ServerOriginatedMessage{Submessage: &pb.ServerOriginatedMessage_Error{Error: "unsupported"}}
}

func TestApplyBuildsWindowSplitsLayoutAndNames(t *testing.T) {
	s := &sim{profiles: map[string]map[string]string{}}
	f := newFake(t, func(req *pb.ClientOriginatedMessage) *pb.ServerOriginatedMessage {
		m := s.handle(req)
		return m
	})
	cmd := func(u string) []string { return []string{"/x y/lazarus", "pane-exec", u} }
	layout := &model.SplitNode{Vertical: true, Children: []*model.SplitNode{
		{Session: &model.TermSession{ID: "s1", Cols: 50, Rows: 40}},
		{Children: []*model.SplitNode{
			{Session: &model.TermSession{ID: "s2", Cols: 29, Rows: 20}},
			{Session: &model.TermSession{ID: "s3", Cols: 29, Rows: 19}},
		}},
	}}
	acts := []restore.TerminalAction{
		{Kind: restore.TAWindow, Ref: "w1", Tab: "t1", Session: "s1", Command: cmd("u1"), Frame: &model.Rect{X: 10, Y: 20, W: 800, H: 600}, Fullscreen: true},
		{Kind: restore.TASplit, Of: "s1", Session: "s2", Vertical: true, Command: cmd("u2")},
		{Kind: restore.TASplit, Of: "s2", Session: "s3", Command: cmd("u3")},
		{Kind: restore.TALayout, Tab: "t1", Root: layout},
		{Kind: restore.TASessionProps, Session: "s2", Props: &restore.SessionProps{Name: "build", Badge: "B", TabColor: "#102030", FontSize: 14, Profile: "Gone"}},
		{Kind: restore.TATabTitle, Tab: "t1", Title: `My "tab"`},
		{Kind: restore.TATab, Ref: "t2", Window: "w1", Session: "s4", Command: cmd("u4")},
		{Kind: restore.TASplit, Of: "s9", Session: "s5", Command: cmd("u5")}, // fails: unknown ref
		{Kind: restore.TAWindowTitle, Window: "w1", Title: "Win"},
		{Kind: restore.TAFocus, Session: "s2"},
		{Kind: restore.TASelectTab, Tab: "t1"},
		{Kind: restore.TAFocus, Session: "s1"},
	}
	ids, err := f.adapter().ApplyRefs(context.Background(), acts)
	if err == nil || !strings.Contains(err.Error(), "s9") {
		t.Errorf("want a soft error for s9, got %v", err)
	}
	if strings.Count(err.Error(), "\n") != 0 {
		t.Errorf("only one action should fail: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.wins) != 1 || len(s.wins[0].tabs) != 2 {
		t.Fatalf("want 1 window with 2 tabs")
	}
	w := s.wins[0]
	if ids["w1"] != w.id || ids["t1"] != w.tabs[0].id || ids["t2"] != w.tabs[1].id || ids["s4"] == "" {
		t.Errorf("ids = %v", ids)
	}
	if !w.fullsc || !strings.Contains(w.frame, `"width":800`) || !strings.Contains(w.frame, `"x":10`) {
		t.Errorf("frame %s fullscreen %v", w.frame, w.fullsc)
	}
	got := s.tree(w.tabs[0].root)
	want := &pb.SplitTreeNode{Vertical: proto.Bool(true), Links: []*pb.SplitTreeNode_SplitTreeLink{
		{Child: &pb.SplitTreeNode_SplitTreeLink_Session{Session: &pb.SessionSummary{UniqueIdentifier: proto.String(ids["s1"]), GridSize: &pb.Size{Width: proto.Int32(50), Height: proto.Int32(40)}}}},
		{Child: &pb.SplitTreeNode_SplitTreeLink_Node{Node: &pb.SplitTreeNode{Vertical: proto.Bool(false), Links: []*pb.SplitTreeNode_SplitTreeLink{
			{Child: &pb.SplitTreeNode_SplitTreeLink_Session{Session: &pb.SessionSummary{UniqueIdentifier: proto.String(ids["s2"]), GridSize: &pb.Size{Width: proto.Int32(29), Height: proto.Int32(20)}}}},
			{Child: &pb.SplitTreeNode_SplitTreeLink_Session{Session: &pb.SessionSummary{UniqueIdentifier: proto.String(ids["s3"]), GridSize: &pb.Size{Width: proto.Int32(29), Height: proto.Int32(19)}}}},
		}}}},
	}}
	if !proto.Equal(got, want) {
		t.Errorf("tree/layout\n got %v\nwant %v", got, want)
	}

	// Command injection: the first create carries the custom command, shell-quoted.
	props := s.creates[0].GetCreateTabRequest().GetCustomProfileProperties()
	if len(props) != 2 || props[0].GetKey() != "Custom Command" || props[0].GetJsonValue() != `"Yes"` ||
		props[1].GetKey() != "Command" || props[1].GetJsonValue() != `"'/x y/lazarus' pane-exec u1"` {
		t.Errorf("command props %v", props)
	}
	// s2 was first tried with its saved (missing) profile, then created with the default.
	if s.creates[1].GetSplitPaneRequest().GetProfileName() != "Gone" || s.creates[2].GetSplitPaneRequest().ProfileName != nil {
		t.Errorf("profile fallback not attempted: %v / %v", fmtReq(s.creates[1]), fmtReq(s.creates[2]))
	}
	for _, inv := range []string{
		ids["s2"] + ` iterm2.set_name(name: "build")`,
		ids["t1"] + ` iterm2.set_title(title: "My \"tab\"")`,
		ids["w1"] + ` iterm2.set_title(title: "Win")`,
	} {
		found := false
		for _, x := range s.invokes {
			found = found || x == inv
		}
		if !found {
			t.Errorf("missing invocation %s in %v", inv, s.invokes)
		}
	}
	p := s.profiles[ids["s2"]]
	if p["Badge Text"] != `"B"` || p["Normal Font"] != `"Menlo-Regular 14"` || p["Use Tab Color"] != "true" || !strings.Contains(p["Tab Color (Dark)"], "Red Component") {
		t.Errorf("profile props %v", p)
	}
	if len(s.activates) != 3 {
		t.Fatalf("activates %v", s.activates)
	}
	if a := s.activates[0]; a.GetSessionId() != ids["s2"] || a.GetOrderWindowFront() {
		t.Errorf("per-tab focus must not raise the window: %v", a)
	}
	if a := s.activates[1]; a.GetTabId() != ids["t1"] || !a.GetSelectTab() {
		t.Errorf("select tab: %v", a)
	}
	if a := s.activates[2]; a.GetSessionId() != ids["s1"] || !a.GetOrderWindowFront() || !a.GetSelectTab() {
		t.Errorf("final focus: %v", a)
	}
}

func TestApplyKeepMapsLiveIDs(t *testing.T) {
	s := &sim{profiles: map[string]map[string]string{}, wins: []*simWin{{id: "pty-LIVE", tabs: []*simTab{{id: "7", root: &simNode{kids: []*simNode{{sess: "LIVE1", w: 80, h: 24}}}}}}}}
	f := newFake(t, s.handle)
	ids, err := f.adapter().ApplyRefs(context.Background(), []restore.TerminalAction{
		{Kind: restore.TAKeep, Ref: "w1", LiveID: "pty-LIVE"},
		{Kind: restore.TAKeep, Session: "uuid-1", LiveID: "LIVE1"},
		{Kind: restore.TATab, Ref: "t2", Window: "w1", Session: "s2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ids["uuid-1"] != "LIVE1" || len(s.wins[0].tabs) != 2 || s.creates[0].GetCreateTabRequest().GetWindowId() != "pty-LIVE" {
		t.Errorf("ids %v creates %v", ids, s.creates)
	}
	if props := s.creates[0].GetCreateTabRequest().GetCustomProfileProperties(); len(props) != 0 {
		t.Errorf("no command means no custom command: %v", props)
	}
}
