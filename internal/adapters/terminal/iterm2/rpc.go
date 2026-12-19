package iterm2

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb"
)

// Thin typed wrappers around Conn.Call. Each checks the response status.

func (c *Conn) ListSessions(ctx context.Context) (*pb.ListSessionsResponse, error) {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_ListSessionsRequest{
		ListSessionsRequest: &pb.ListSessionsRequest{}}})
	if err != nil {
		return nil, err
	}
	r := m.GetListSessionsResponse()
	if r == nil {
		return nil, fmt.Errorf("iterm2: list sessions: empty response")
	}
	return r, nil
}

func (c *Conn) Focus(ctx context.Context) (*pb.FocusResponse, error) {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_FocusRequest{
		FocusRequest: &pb.FocusRequest{}}})
	if err != nil {
		return nil, err
	}
	return m.GetFocusResponse(), nil
}

// Variables reads variables in one scope. Exactly one of session/tab/window is used (in that order).
// Values are decoded from JSON; unset variables are absent from the map.
func (c *Conn) Variables(ctx context.Context, scope, id string, names ...string) (map[string]any, error) {
	req := &pb.VariableRequest{Get: names}
	switch scope {
	case "session":
		req.Scope = &pb.VariableRequest_SessionId{SessionId: id}
	case "tab":
		req.Scope = &pb.VariableRequest_TabId{TabId: id}
	case "window":
		req.Scope = &pb.VariableRequest_WindowId{WindowId: id}
	default:
		req.Scope = &pb.VariableRequest_App{App: true}
	}
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_VariableRequest{VariableRequest: req}})
	if err != nil {
		return nil, err
	}
	r := m.GetVariableResponse()
	if r.GetStatus() != pb.VariableResponse_OK {
		return nil, fmt.Errorf("iterm2: variables %s %s: %s", scope, id, r.GetStatus())
	}
	out := map[string]any{}
	for i, v := range r.GetValues() {
		if i >= len(names) || v == "" || v == "null" {
			continue
		}
		var x any
		if json.Unmarshal([]byte(v), &x) == nil && x != nil {
			out[names[i]] = x // #nosec G602 -- i < len(names) checked above
		}
	}
	return out, nil
}

func (c *Conn) GetProfileProperties(ctx context.Context, session string, keys ...string) (map[string]json.RawMessage, error) {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_GetProfilePropertyRequest{
		GetProfilePropertyRequest: &pb.GetProfilePropertyRequest{Session: proto.String(session), Keys: keys}}})
	if err != nil {
		return nil, err
	}
	r := m.GetGetProfilePropertyResponse()
	if r.GetStatus() != pb.GetProfilePropertyResponse_OK {
		return nil, fmt.Errorf("iterm2: get profile property %s: %s", session, r.GetStatus())
	}
	out := map[string]json.RawMessage{}
	for _, p := range r.GetProperties() {
		out[p.GetKey()] = json.RawMessage(p.GetJsonValue())
	}
	return out, nil
}

// SetProfileProperties sets keys (values are marshalled to JSON) on one session's profile copy.
func (c *Conn) SetProfileProperties(ctx context.Context, session string, kv map[string]any) error {
	req := &pb.SetProfilePropertyRequest{Target: &pb.SetProfilePropertyRequest_Session{Session: session}}
	for _, k := range sortedKeys(kv) {
		b, err := json.Marshal(kv[k])
		if err != nil {
			return err
		}
		req.Assignments = append(req.Assignments, &pb.SetProfilePropertyRequest_Assignment{Key: proto.String(k), JsonValue: proto.String(string(b))})
	}
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_SetProfilePropertyRequest{SetProfilePropertyRequest: req}})
	if err != nil {
		return err
	}
	if s := m.GetSetProfilePropertyResponse().GetStatus(); s != pb.SetProfilePropertyResponse_OK {
		return fmt.Errorf("iterm2: set profile property %s: %s", session, s)
	}
	return nil
}

func (c *Conn) GetProperty(ctx context.Context, window, session, name string) (string, error) {
	req := &pb.GetPropertyRequest{Name: proto.String(name)}
	if window != "" {
		req.Identifier = &pb.GetPropertyRequest_WindowId{WindowId: window}
	} else {
		req.Identifier = &pb.GetPropertyRequest_SessionId{SessionId: session}
	}
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_GetPropertyRequest{GetPropertyRequest: req}})
	if err != nil {
		return "", err
	}
	r := m.GetGetPropertyResponse()
	if r.GetStatus() != pb.GetPropertyResponse_OK {
		return "", fmt.Errorf("iterm2: get property %s: %s", name, r.GetStatus())
	}
	return r.GetJsonValue(), nil
}

func (c *Conn) SetWindowProperty(ctx context.Context, window, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_SetPropertyRequest{SetPropertyRequest: &pb.SetPropertyRequest{
		Identifier: &pb.SetPropertyRequest_WindowId{WindowId: window}, Name: proto.String(name), JsonValue: proto.String(string(b))}}})
	if err != nil {
		return err
	}
	if s := m.GetSetPropertyResponse().GetStatus(); s != pb.SetPropertyResponse_OK {
		return fmt.Errorf("iterm2: set window %s %s: %s", window, name, s)
	}
	return nil
}

// CreateTab creates a tab in window (or a new window when window is ""). Returns window, tab, session ids.
func (c *Conn) CreateTab(ctx context.Context, window, profile string, props []*pb.ProfileProperty) (string, string, string, error) {
	req := &pb.CreateTabRequest{CustomProfileProperties: props}
	if window != "" {
		req.WindowId = proto.String(window)
	}
	if profile != "" {
		req.ProfileName = proto.String(profile)
	}
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_CreateTabRequest{CreateTabRequest: req}})
	if err != nil {
		return "", "", "", err
	}
	r := m.GetCreateTabResponse()
	if s := r.GetStatus(); s != pb.CreateTabResponse_OK && s != pb.CreateTabResponse_INVALID_TAB_INDEX {
		return "", "", "", fmt.Errorf("iterm2: create tab: %s", s)
	}
	return r.GetWindowId(), strconv.Itoa(int(r.GetTabId())), r.GetSessionId(), nil
}

func (c *Conn) SplitPane(ctx context.Context, session string, vertical, before bool, profile string, props []*pb.ProfileProperty) (string, error) {
	dir := pb.SplitPaneRequest_HORIZONTAL
	if vertical {
		dir = pb.SplitPaneRequest_VERTICAL
	}
	req := &pb.SplitPaneRequest{Session: proto.String(session), SplitDirection: dir.Enum(), Before: proto.Bool(before), CustomProfileProperties: props}
	if profile != "" {
		req.ProfileName = proto.String(profile)
	}
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_SplitPaneRequest{SplitPaneRequest: req}})
	if err != nil {
		return "", err
	}
	r := m.GetSplitPaneResponse()
	if r.GetStatus() != pb.SplitPaneResponse_OK {
		return "", fmt.Errorf("iterm2: split %s: %s", session, r.GetStatus())
	}
	if len(r.GetSessionId()) == 0 {
		return "", fmt.Errorf("iterm2: split %s: no session id returned (tmux session?)", session)
	}
	return r.GetSessionId()[0], nil
}

func (c *Conn) SetTabLayout(ctx context.Context, tab string, root *pb.SplitTreeNode) error {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_SetTabLayoutRequest{
		SetTabLayoutRequest: &pb.SetTabLayoutRequest{TabId: proto.String(tab), Root: root}}})
	if err != nil {
		return err
	}
	if s := m.GetSetTabLayoutResponse().GetStatus(); s != pb.SetTabLayoutResponse_OK {
		return fmt.Errorf("iterm2: set tab layout %s: %s", tab, s)
	}
	return nil
}

// iterm2Encode encodes a string argument for an invocation, like the Python library's iterm2_encode.
func iterm2Encode(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// InvokeMethod calls a built-in method (e.g. iterm2.set_title) with receiver as the target id.
func (c *Conn) InvokeMethod(ctx context.Context, receiver, invocation string) (string, error) {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_InvokeFunctionRequest{
		InvokeFunctionRequest: &pb.InvokeFunctionRequest{
			Context:    &pb.InvokeFunctionRequest_Method_{Method: &pb.InvokeFunctionRequest_Method{Receiver: proto.String(receiver)}},
			Invocation: proto.String(invocation),
			Timeout:    proto.Float64(-1),
		}}})
	if err != nil {
		return "", err
	}
	r := m.GetInvokeFunctionResponse()
	if e := r.GetError(); e != nil {
		return "", fmt.Errorf("iterm2: %s on %s: %s %s", invocation, receiver, e.GetStatus(), e.GetErrorReason())
	}
	return r.GetSuccess().GetJsonResult(), nil
}

func (c *Conn) Activate(ctx context.Context, req *pb.ActivateRequest) error {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_ActivateRequest{ActivateRequest: req}})
	if err != nil {
		return err
	}
	if s := m.GetActivateResponse().GetStatus(); s != pb.ActivateResponse_OK {
		return fmt.Errorf("iterm2: activate: %s", s)
	}
	return nil
}

func (c *Conn) SendText(ctx context.Context, session, text string) error {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_SendTextRequest{
		SendTextRequest: &pb.SendTextRequest{Session: proto.String(session), Text: proto.String(text)}}})
	if err != nil {
		return err
	}
	if s := m.GetSendTextResponse().GetStatus(); s != pb.SendTextResponse_OK {
		return fmt.Errorf("iterm2: send text %s: %s", session, s)
	}
	return nil
}

func (c *Conn) GetBuffer(ctx context.Context, session string, trailing int32) (*pb.GetBufferResponse, error) {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_GetBufferRequest{
		GetBufferRequest: &pb.GetBufferRequest{Session: proto.String(session), LineRange: &pb.LineRange{TrailingLines: proto.Int32(trailing)}}}})
	if err != nil {
		return nil, err
	}
	r := m.GetGetBufferResponse()
	if r.GetStatus() != pb.GetBufferResponse_OK {
		return nil, fmt.Errorf("iterm2: get buffer %s: %s", session, r.GetStatus())
	}
	return r, nil
}

// Notify subscribes (or unsubscribes) to one notification type. ALREADY_SUBSCRIBED counts as success.
func (c *Conn) Notify(ctx context.Context, req *pb.NotificationRequest) error {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_NotificationRequest{NotificationRequest: req}})
	if err != nil {
		return err
	}
	switch s := m.GetNotificationResponse().GetStatus(); s {
	case pb.NotificationResponse_OK, pb.NotificationResponse_ALREADY_SUBSCRIBED, pb.NotificationResponse_NOT_SUBSCRIBED:
		return nil
	default:
		return fmt.Errorf("iterm2: notification %s: %s", req.GetNotificationType(), s)
	}
}

// CloseSessions closes sessions by exact id (force: no confirmation).
func (c *Conn) CloseSessions(ctx context.Context, ids ...string) error {
	return c.close(ctx, &pb.CloseRequest{Target: &pb.CloseRequest_Sessions{Sessions: &pb.CloseRequest_CloseSessions{SessionIds: ids}}, Force: proto.Bool(true)})
}

// CloseWindows closes windows by exact id (force: no confirmation).
func (c *Conn) CloseWindows(ctx context.Context, ids ...string) error {
	return c.close(ctx, &pb.CloseRequest{Target: &pb.CloseRequest_Windows{Windows: &pb.CloseRequest_CloseWindows{WindowIds: ids}}, Force: proto.Bool(true)})
}

func (c *Conn) close(ctx context.Context, req *pb.CloseRequest) error {
	m, err := c.Call(ctx, &pb.ClientOriginatedMessage{Submessage: &pb.ClientOriginatedMessage_CloseRequest{CloseRequest: req}})
	if err != nil {
		return err
	}
	for _, s := range m.GetCloseResponse().GetStatuses() {
		if s != pb.CloseResponse_OK {
			return fmt.Errorf("iterm2: close: %s", s)
		}
	}
	return nil
}
