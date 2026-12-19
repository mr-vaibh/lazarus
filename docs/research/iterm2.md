# iTerm2 API research (for a native Go client)

Target: iTerm2 3.6.10 (installed), macOS arm64. All findings come from reading source at tag
`v3.6.10` (commit `a19c18e6cb9c5a0260b6368c7e02df102f0593c8`) of github.com/gnachman/iTerm2 and from
https://iterm2.com/documentation-variables.html. Nothing was run against the live iTerm2 socket or
AppleScript while gathering this.

Files read: `proto/api.proto`; `api/library/python/iterm2/iterm2/{connection,auth,rpc,session,tab,window,util,notifications,profile,color}.py`;
`sources/{iTermAPIServer,iTermWebSocketConnection,iTermAPIHelper,iTermRequestCookieCommand,PTYTab,iTermApplicationDelegate,iTermRestorableStateController,GeneralPreferencesViewController,iTermPreferences,iTermUserDefaults,iTermAdvancedSettingsModel}.m`,
`sources/proto/iTermWebSocketCookieJar.m`, `iTerm2.sdef`.

---

## 1. api.proto

* Saved to `internal/adapters/terminal/iterm2/proto/api.proto`. It has a 3-line header comment with the source URL and the tag/commit. The rest is unmodified.
* `syntax = "proto2";` and `package iterm2;`. The only option is `objc_class_prefix = "ITM"`. **There is no `go_package`.**
  Generate with e.g. `protoc --go_out=. --go_opt=Mapi.proto=github.com/<mod>/internal/adapters/terminal/iterm2/proto;itermpb api.proto`
  (or add `option go_package` locally).
* Because it is proto2, every scalar is `optional` and has presence. In Go they become pointers (`proto.String`, `proto.Int64`, …), with `GetX()` accessors.
* Python lib version in this tag: `iterm2/_version.py` → `2.13`. Server protocol version header: `X-iTerm2-Protocol-Version: 1.11`.

## 2. Connection protocol

### Transport
* **Unix domain socket** `~/Library/Application Support/iTerm2/private/socket` (dir `private/` is created by iTerm2; socket is chmod 0600).
  The server (`iTermAPIServer.m`) in 3.6.10 **only listens on the Unix socket**. There is no TCP listener in the server source.
  The Python lib still falls back to `ws://localhost:1912` when the socket file is missing. That is legacy (pre-3.3.12) and dead for us, so Lazarus should not implement it.
* The server checks the peer **euid** (getpeereid). It must equal iTerm2's euid, or the connection is rejected.
* It is an HTTP/1.1 WebSocket upgrade over that socket: `GET /` (path **must** be exactly `/`, else 400).
  Python: `websockets.unix_connect(path, "ws://localhost/", subprotocols=["api.iterm2.com"], extra_headers=..., ping_interval=None, max_size=None)`.
  In Go, use `github.com/coder/websocket` or `gorilla/websocket` with a custom `NetDialContext` that dials `unix` and URL `ws://localhost/`.

### Required/checked request headers (`iTermWebSocketConnection.m newWebSocketConnectionForRequest:`)
| Header | Requirement |
|---|---|
| `Upgrade: websocket`, `Connection: Upgrade` | case-insensitive exact match |
| `Sec-WebSocket-Protocol: api.iterm2.com` | exact (case-insensitive) |
| `Sec-WebSocket-Key`, `Sec-WebSocket-Version` (>= 13) | required |
| `Host` | required. Without the port it must be `localhost`, `127.0.0.1` or `[::1]` |
| `Origin` | required, and its URL host must be `localhost`. Python sends `ws://localhost/` |
| `x-iterm2-library-version` | **required**, format `"<name> <decimal>"` with exactly one space. For `python` the minimum is `0.24`. Send `python 2.13` to be safe (another name has no minimum entry; it probably passes, but that is untested) |
| `x-iterm2-cookie` | optional. Must match a cookie in iTerm2's cookie jar to be "preauthorized" |
| `x-iterm2-key` | optional. Ties the connection to the Script Console entry. Use the key returned with the cookie |
| `x-iterm2-advisory-name` | optional. The display name in the console (shown as `≈name`) |
| `x-iterm2-disable-auth-ui` | optional. If **present (any value)**, iTerm2 will not show the "Allow Python API usage?" modal and rejects instead (401). Python always sends `"true"` |

Response: `101 Switching Protocols` with `Sec-WebSocket-Protocol: api.iterm2.com` and `X-iTerm2-Protocol-Version: 1.11`.
Failure codes: **401** for unauthorized (bad or missing cookie with the auth UI disabled, or the user clicked Cancel), **406** when the library version is too old, **400** for a malformed upgrade.

### Authorization flow (`iTermAPIHelper apiServerAuthorizeProcesses:`)
1. A valid cookie was presented → allowed ("Script launched by user action").
2. Else, if "Allow all apps to connect" is on → allowed. That setting is the root-owned file `~/Library/Application Support/iTerm2/disable-automation-auth` with magic contents. **It is absent on this machine**, so auth is required.
3. Else, if `x-iterm2-disable-auth-ui` is present → reject (401).
4. Else iTerm2 shows a modal: "Allow Python API Usage? Another process is trying to use the iTerm2 API…" with buttons OK / Cancel / More Info / Always.
   "Always" sets the advanced setting `SetCookie=YES`, after a second confirmation. New sessions then get an `ITERM2_COOKIE` env var.

### Getting a cookie (AppleScript; `auth.py`, `iTermRequestCookieCommand.m`, `iTerm2.sdef`)
```applescript
tell application "iTerm2" to request cookie and key for app named "Lazarus"
```
* Reply: a single string `"<cookie> <key>"`, space-separated. The cookie is 32 random bytes as lowercase hex. The key is a UUID string.
  With no `for app named` you get the cookie only.
* Side effect: it adds a Script Console history entry `≈Lazarus` with "API permission granted by Applescript."
* Errors: AppleScript error 1 "The Python API is not enabled." if EnableAPIServer is off. -2740/-2741 means iTerm2 is too old.
  Python first checks `application "iTerm2" is running` when it is not allowed to launch iTerm2. Note that `tell application` will **launch** iTerm2 if it is not running.
* **Cookies are single-use**: `consumeCookie` removes the cookie on first successful use (unless it ends in `_`). Lazarus must request a fresh cookie for every connection.
  The Python lib does the same: it deletes `ITERM2_COOKIE`/`ITERM2_KEY` from its env after each connect attempt.
* **First use prompt**: running `osascript` (or NSAppleScript) to send Apple Events to iTerm2 triggers macOS TCC **Automation** consent:
  "“<responsible app>” wants access to control “iTerm2”". The responsible app is the app that launched the process, so for a CLI run inside iTerm2 that is iTerm2 itself (or the terminal app it ran from).
  If the user denies it, the error is -1743 and only System Settings > Privacy & Security > Automation fixes it. No iTerm2-side dialog appears when the cookie is valid.
* `ITERM2_COOKIE` env: Python skips AppleScript if `ITERM2_COOKIE` is already set. That happens for scripts launched by iTerm2 itself (Scripts menu / AutoLaunch), or for any session when the `SetCookie` advanced setting is on. `SetCookie` is not set on this machine.
  The env cookie is also single-use, so on a 401 Python falls back to AppleScript once (`authenticate(force=True)`).

**Recommended Go flow**: (1) if `ITERM2_COOKIE`/`ITERM2_KEY` are present in env, try them first; (2) otherwise, or after a 401, run
`osascript -e 'tell application "iTerm2" to request cookie and key for app named "Lazarus"'`, split on a space, and connect with
`x-iterm2-cookie`, `x-iterm2-key`, `x-iterm2-advisory-name: Lazarus`, `x-iterm2-library-version: python 2.13`, `x-iterm2-disable-auth-ui: true`, `Origin: ws://localhost/`.
Before invoking AppleScript, check that iTerm2 is running with `pgrep -x iTerm2` or `NSRunningApplication`, to avoid launching it accidentally.

## 3. Message framing

* Each WebSocket **binary** frame carries exactly one serialized protobuf: client→server `iterm2.ClientOriginatedMessage`, server→client `iterm2.ServerOriginatedMessage`.
  The server parses only binary opcodes (text frames are ignored). It answers WS pings. Python disables keepalive pings (`ping_interval=None`).
* `ClientOriginatedMessage { optional int64 id = 1; oneof submessage { <X>Request x_request = 100..133 } }`
* `ServerOriginatedMessage { optional int64 id = 1; oneof submessage { string error = 2; <X>Response = 100..133; Notification notification = 1000 } }`
  * The response `id` echoes the request `id`. Responses may arrive **out of order** because handlers are asynchronous, so correlate by id.
  * `error` (field 2) is set when the request was malformed or unknown. Python raises `RPCException(error)`.
  * `notification` (1000) is unsolicited, with **no `id`**.
    Python numbers request ids from **0**, and a notification also reads as id 0 in proto2. In Go, **start ids at 1** and route to the notification handler whenever `notification` is set (use `GetNotification() != nil`, not the id).
* Oneof field numbers (request ↔ response use the same number and name stem):
  100 get_buffer, 101 get_prompt, 102 transaction, 103 notification, 104 register_tool, 105 set_profile_property,
  106 list_sessions, 107 send_text, 108 create_tab, 109 split_pane, 110 get_profile_property, 111 set_property,
  112 get_property, 113 inject, 114 activate, 115 variable, 116 saved_arrangement, 117 focus, 118 list_profiles,
  119 server_originated_rpc_result, 120 restart_session, 121 menu_item, 122 set_tab_layout, 123 get_broadcast_domains,
  124 tmux, 125 reorder_tabs, 126 preferences, 127 color_preset, 128 selection, 129 status_bar_component,
  130 set_broadcast_domains, 131 close, 132 invoke_function, 133 list_prompts.
* `TransactionRequest{begin: true/false}` freezes iTerm2's main loop between begin and end. Other requests sent while it is open run atomically.
  Use it to snapshot consistently, for example `number_of_lines` followed by `GetBuffer`. Keep it short. Responses: `OK`, `NO_TRANSACTION`, `ALREADY_IN_TRANSACTION`.
* Session id special values: `"all"` (accepted only where documented) and `"active"`.

## 4. Requests used by Lazarus

### 4.1 List windows/tabs/sessions + split tree — `ListSessionsRequest {}` → `ListSessionsResponse`
```
ListSessionsResponse { repeated Window windows = 1; repeated SessionSummary buried_sessions = 2; }
  Window { repeated Tab tabs = 1; optional string window_id = 2; optional Frame frame = 3; optional int32 number = 4; }
  Tab    { optional SplitTreeNode root = 3; optional string tab_id = 2; optional string tmux_window_id = 4;
           optional string tmux_connection_id = 5; repeated SessionSummary minimized_sessions = 6; }
SplitTreeNode { optional bool vertical = 1; repeated SplitTreeLink links = 2;
  SplitTreeLink { oneof child { SessionSummary session = 1; SplitTreeNode node = 2; } } }
SessionSummary { optional string unique_identifier = 1; optional Frame frame = 2; optional Size grid_size = 3; optional string title = 4; }
Frame { Point origin = 1; Size size = 2 }  Point { int32 x, y }  Size { int32 width, height }
```
* `window_id` is the terminal GUID string (e.g. `pty-XXXXXXXX-...`). `tab_id` is the decimal string of `tab.uniqueId`. `unique_identifier` is the session GUID (the same as the UUID part of `$ITERM_SESSION_ID`, which is `wNtNpN:GUID`).
* Window order in `windows` follows `[iTermController terminals]`. Tab order is the window's tab order. Link order is the NSSplitView subview order, left→right or top→bottom.
* The tree mirrors the NSSplitViews (`PTYTab _recursivePopulateSplitTreeNode`). `vertical = splitview.isVertical`:
  **true = vertical dividers, so children are side by side (columns)**; false = horizontal dividers, so children are stacked (rows).
  The root is always a node, even with a single session. A node's children alternate orientation in practice.
* Session `frame` = the SessionView frame in its **parent split view's coordinates**, in points. `grid_size` = columns × rows (`screen.width/height`). `title` = session `name`.
* Window `frame` = `NSWindow.frame`, in global Cocoa screen coordinates and **points**. Origin is the **bottom-left of the primary display**, y grows upward, and the frame includes the title bar.
* `minimized_sessions` is filled only when a tab has a **maximized** pane (other panes "minimized"); these are not in `root`. Buried sessions are top-level in `buried_sessions`.
* `tmux_window_id` is **always set** (it is `-1` for non-tmux tabs). `tmux_connection_id` is set only for tmux-integration tabs, so use that to detect tmux. Do not rely on HasField(tmux_window_id).
* `LayoutChangedNotification { ListSessionsResponse list_sessions_response = 1 }` delivers the same structure on every layout change.

### 4.2 Window frame / fullscreen — `GetPropertyRequest` / `SetPropertyRequest`
```
GetPropertyRequest { oneof identifier { string window_id = 1; string session_id = 3; } optional string name = 2; }
GetPropertyResponse { Status status = 1 {OK, UNRECOGNIZED_NAME, INVALID_TARGET}; optional string json_value = 2; }
SetPropertyRequest { oneof identifier { string window_id = 1; string session_id = 5; } optional string name = 3; optional string json_value = 4; }
SetPropertyResponse { Status status = 1 {OK, UNRECOGNIZED_NAME, INVALID_VALUE, INVALID_TARGET, DEFERRED, IMPOSSIBLE, FAILED} }
```
* Window names (complete list in 3.6.10): `"frame"` → `{"origin":{"x":N,"y":N},"size":{"width":N,"height":N}}` (Cocoa global coordinates, as above; values can be fractional), and
  `"fullscreen"` → `true|false` (the getter reports `anyFullScreen`, which counts native or non-native fullscreen; the setter toggles and may return `FAILED`).
* Session names: `"grid_size"` get/set (`{"width","height"}`). **Getter quirk**: the API helper returns `screen.width-1`/`height-1`, so prefer `SessionSummary.grid_size`.
  Other session names: `"buried"` (get/set bool) and `"number_of_lines"` (get only) → `{"overflow","grid","history","first_visible"}`.
* **There is no minimized/miniaturized property** for windows in the API. Workarounds: the window variable `style` (normal / native full screen / …), or AppleScript/AX (out of scope). Lazarus cannot read or restore a minimized (Dock) state through the API.
* The window **variable** `frame` (array `[x, y, w, h]`) and the window variable `style` can be read through `VariableRequest`.

### 4.3 Create tab / window — `CreateTabRequest` → `CreateTabResponse`
```
CreateTabRequest { optional string profile_name = 1;   // unset = default profile
                   optional string window_id = 2;      // unset = NEW WINDOW
                   optional uint32 tab_index = 3;      // only if window_id set
                   optional string command = 4 [deprecated];
                   repeated ProfileProperty custom_profile_properties = 5; }
CreateTabResponse { Status status = 1 {OK, INVALID_PROFILE_NAME, INVALID_WINDOW_ID, INVALID_TAB_INDEX(tab still created), MISSING_SUBSTITUTION};
                    optional string window_id = 2; optional int32 tab_id = 3; /* NOTE int32, ListSessions uses string */ optional string session_id = 4; }
ProfileProperty { optional string key = 1; optional string json_value = 2; }
```
To create a new window, omit `window_id`. Python `Window.async_create(profile, command, profile_customizations)` does exactly this, then sets the frame afterwards.

### 4.4 Split pane — `SplitPaneRequest` → `SplitPaneResponse`
```
SplitPaneRequest { optional string session = 1;
                   optional SplitDirection split_direction = 2;   // enum { VERTICAL = 0; HORIZONTAL = 1; }
                   optional bool before = 3 [default=false];      // true => new pane left/above
                   optional string profile_name = 4;
                   repeated ProfileProperty custom_profile_properties = 5; }
SplitPaneResponse { Status status = 1 {OK, SESSION_NOT_FOUND, INVALID_PROFILE_NAME, CANNOT_SPLIT, MALFORMED_CUSTOM_PROFILE_PROPERTY};
                    repeated string session_id = 2; }   // empty for tmux sessions (split happens asynchronously)
```
`VERTICAL` means a vertical divider, so the new pane is left or right. This matches `SplitTreeNode.vertical = true`.
Python always sets `split_direction` explicitly (VERTICAL=0 is the proto2 default, but set it anyway).
To rebuild a tree, split recursively. Then adjust sizes with `SetTabLayoutRequest { SplitTreeNode root = 1; string tab_id = 2; }`.
The tree must match the live tree exactly, including `vertical`. Only `grid_size`s may change, and they must sum consistently.
Statuses: `OK, BAD_TAB_ID, WRONG_TREE, INVALID_SIZE`.

### 4.5 Profile properties (per-session copy) — `SetProfilePropertyRequest`
```
SetProfilePropertyRequest { oneof target { string session = 1; GuidList guid_list = 2; }
                            optional string key = 3 [deprecated]; optional string json_value = 4 [deprecated];
                            repeated Assignment assignments = 5; /* Assignment { key = 1; json_value = 2; } */ }
SetProfilePropertyResponse { Status {OK, SESSION_NOT_FOUND, REQUEST_MALFORMED, BAD_GUID} }
GetProfilePropertyRequest { optional string session = 1; repeated string keys = 2; } → GetProfilePropertyResponse { status = 1; repeated ProfileProperty properties = 3; }
```
Targeting `session` modifies only that session's copy of the profile, not the underlying profile. Keys (plist names) and JSON values:
* Badge: `"Badge Text"` → JSON string (interpolated string).
* Tab colour: `"Use Tab Color"` → `true`, and `"Tab Color"` → `{"Red Component":0..1,"Green Component":0..1,"Blue Component":0..1,"Alpha Component":0..1,"Color Space":"sRGB"}` (or `"Calibrated"`/`"P3"`).
  Light and dark variants exist as `"Tab Color (Light)"`/`"(Dark)"` when "use separate colors" is on.
* Font: `"Normal Font"` → `"Menlo-Regular 12"` (PostScript name, a space, then the size). Non-ASCII font: `"Non Ascii Font"`.
* Others useful at creation time (as `custom_profile_properties` on CreateTab/SplitPane): `"Custom Directory"` = `"Yes"|"No"|"Recycle"|"Advanced"`, `"Working Directory"`, `"Custom Command"` = `"Yes"|"No"`, `"Command"`, `"Name"`, `"Initial Text"`, `"Title Components"`.

### 4.6 Close — `CloseRequest`
```
CloseRequest { oneof target { CloseTabs tabs = 1 {repeated string tab_ids}; CloseSessions sessions = 2 {repeated string session_ids};
                              CloseWindows windows = 3 {repeated string window_ids}; } optional bool force = 4; }
CloseResponse { repeated Status statuses = 1 {OK, NOT_FOUND, USER_DECLINED}; }
```
Without `force`, iTerm2 may show its "running job, close?" confirmation, which returns USER_DECLINED.

### 4.7 Activate/focus — `ActivateRequest`
```
ActivateRequest { oneof identifier { string window_id = 1; string tab_id = 2; string session_id = 3; }
                  optional bool order_window_front = 4; optional bool select_tab = 5; optional bool select_session = 6;
                  optional App activate_app = 7 { bool raise_all_windows = 1; bool ignoring_other_apps = 2; } }
ActivateResponse { Status {OK, BAD_IDENTIFIER, INVALID_OPTION} }
```
`FocusRequest {}` → `FocusResponse { repeated FocusChangedNotification notifications = 1; }` is a full snapshot of the current key window, the selected tab per window, and the active session per tab.

### 4.8 Send text — `SendTextRequest { optional string session = 1; optional string text = 2; optional bool suppress_broadcast = 3; }`
→ `SendTextResponse { Status {OK, SESSION_NOT_FOUND} }`. The text is typed as input (add `\r` to run a command).
`InjectRequest { repeated string session_id = 1; bytes data = 2; }` makes bytes appear as program **output** (useful for printing a "restored by Lazarus" banner without running anything).

### 4.9 Buffer / scrollback — `GetBufferRequest`
```
GetBufferRequest { optional string session = 1; optional LineRange line_range = 2; optional bool include_styles = 3; }
LineRange { oneof-ish: optional bool screen_contents_only = 1; optional int32 trailing_lines = 2; optional WindowedCoordRange windowed_coord_range = 3; }
WindowedCoordRange { CoordRange coord_range = 1; Range columns = 2; }   CoordRange { Coord start = 1; Coord end = 2; }  Coord { int32 x = 1; int64 y = 2; }
GetBufferResponse { Status status = 1 {OK, SESSION_NOT_FOUND, INVALID_LINE_RANGE, REQUEST_MALFORMED};
                    repeated LineContents contents = 3; Coord cursor = 4; WindowedCoordRange windowed_coord_range = 6;
                    /* deprecated: Range range = 2; int64 num_lines_above_screen = 5 */ }
LineContents { optional string text = 1; repeated CodePointsPerCell code_points_per_cell = 2;
               optional Continuation continuation = 3 {CONTINUATION_HARD_EOL = 1, CONTINUATION_SOFT_EOL = 2}; repeated CellStyle style = 4; }
```
* Total line count: `GetPropertyRequest{session_id, name:"number_of_lines"}` → JSON `{"overflow":O,"grid":G,"history":H,"first_visible":F}`.
  Absolute line numbers that still exist run from `O` to `O+H+G-1`. Lines below `O` were dropped from history.
* Full scrollback, as Python `async_get_contents(first_line, n)` does: inside a Transaction, read `number_of_lines`, then
  `GetBuffer{ line_range{ windowed_coord_range{ coord_range{ start{x:0,y:O}, end{x:0,y:O+H+G} } } } }`.
  Simpler: `trailing_lines = H+G`. For lines that wrap, join while `continuation == CONTINUATION_SOFT_EOL`.
* There is no API to write scrollback back. On restore, use `InjectRequest` (output) to replay saved text.

### 4.10 Notifications — `NotificationRequest` → `NotificationResponse`, then a stream of `ServerOriginatedMessage.notification`
```
NotificationRequest { optional string session = 1;           // ignored for NEW_SESSION/TERMINATE/LAYOUT/FOCUS/...; "all" ok for per-session types
                      optional bool subscribe = 2;            // true sub / false unsub
                      optional NotificationType notification_type = 3;
                      oneof arguments { RPCRegistrationRequest rpc_registration_request = 4; KeystrokeMonitorRequest keystroke_monitor_request = 5;
                                        VariableMonitorRequest variable_monitor_request = 6; ProfileChangeRequest profile_change_request = 7;
                                        KeystrokeFilterRequest keystroke_filter_request = 8; PromptMonitorRequest prompt_monitor_request = 9; } }
NotificationResponse { Status {OK, SESSION_NOT_FOUND, REQUEST_MALFORMED, NOT_SUBSCRIBED, ALREADY_SUBSCRIBED, DUPLICATE_SERVER_ORIGINATED_RPC, INVALID_IDENTIFIER} }
enum NotificationType { NOTIFY_ON_KEYSTROKE=1; NOTIFY_ON_SCREEN_UPDATE=2; NOTIFY_ON_PROMPT=3; NOTIFY_ON_LOCATION_CHANGE=4 (deprecated);
  NOTIFY_ON_CUSTOM_ESCAPE_SEQUENCE=5; NOTIFY_ON_NEW_SESSION=6; NOTIFY_ON_TERMINATE_SESSION=7; NOTIFY_ON_LAYOUT_CHANGE=8;
  NOTIFY_ON_FOCUS_CHANGE=9; NOTIFY_ON_SERVER_ORIGINATED_RPC=10; NOTIFY_ON_BROADCAST_CHANGE=11; NOTIFY_ON_VARIABLE_CHANGE=12;
  NOTIFY_ON_PROFILE_CHANGE=13; KEYSTROKE_FILTER=14; }
VariableMonitorRequest { optional string name = 1; optional VariableScope scope = 2 {SESSION=1,TAB=2,WINDOW=3,APP=4}; optional string identifier = 3; }
   // for VARIABLE_CHANGE leave `session` unset; identifier = session/tab/window id, "" for APP (Python sends ""), "all"/"active" allowed
Notification { 1 keystroke_notification; 2 screen_update_notification; 3 prompt_notification; 5 custom_escape_sequence_notification;
               6 new_session_notification {session_id}; 7 terminate_session_notification {session_id};
               8 layout_changed_notification {ListSessionsResponse list_sessions_response};
               9 focus_changed_notification { oneof event { bool application_active = 1; Window window = 2 {WindowStatus window_status, window_id};
                                              string selected_tab = 3; string session = 4; } };
               11 broadcast_domains_changed; 12 variable_changed_notification {VariableScope scope=1; string identifier=2; string name=3; string json_new_value=4 /* "null" if unset */};
               13 profile_changed_notification {guid} }
```
`Notification` uses plain optional fields, not a oneof, so check each one for nil. NEW_SESSION also fires when a closed session is undone.
`PromptMonitorRequest { repeated PromptMonitorMode modes = 1 {PROMPT=1, COMMAND_START=2, COMMAND_END=3} }`.

### 4.11 Variables — `VariableRequest` → `VariableResponse`
```
VariableRequest { oneof scope { string session_id = 1; string tab_id = 4; bool app = 5; string window_id = 6; }
                  repeated Set set = 2 { optional string name = 1; optional string value = 2 /* JSON */ };
                  repeated string get = 3;   // "*" => all variables as one JSON dict
                }
VariableResponse { Status status = 1 {OK, SESSION_NOT_FOUND, INVALID_NAME, MISSING_SCOPE, TAB_NOT_FOUND, MULTI_GET_DISALLOWED, WINDOW_NOT_FOUND};
                   repeated string values = 2; }   // 1:1 with `get`, JSON-encoded, "null" if unset
```
* **Sets are allowed only for `user.<name>`, with no further dots**. Anything else returns INVALID_NAME, which applies to every scope.
  So `user.lazarusId` works as a tag on a session, tab or window.
* `"all"` is allowed as an id only when there are no gets.
* You can read paths through references, e.g. `get: ["tab.titleOverride"]` from session scope, or `"currentTab.currentSession.path"` from window scope.

### 4.12 InvokeFunction (titles/names)
```
InvokeFunctionRequest { oneof context { Tab tab = 1 {tab_id}; Session session = 2 {session_id}; Window window = 3 {window_id}; App app = 4 {};
                                        Method method = 7 { optional string receiver = 1; } }
                        optional string invocation = 5; optional double timeout = 6 [default=-1]; }
InvokeFunctionResponse { oneof disposition { Error error = 1 {Status status {TIMEOUT=1,FAILED=2,REQUEST_MALFORMED=3,INVALID_ID=4}; string error_reason}; Success success = 2 {string json_result}; } }
```
Built-in methods (proto comment): `window.set_title(title)`, `session.set_name(name)`, `session.run_tmux_command(command)`,
`tab.set_title(title)`, `tab.select_pane_in_direction(direction)`, plus the coprocess and status-bar helpers.
The Python calls look like this (`rpc.async_invoke_method`: `method.receiver = <id>`, `timeout = -1`):
* `Tab.async_set_title(t)` → `invocation = 'iterm2.set_title(title: "<t>")'`, `method.receiver = tab_id`
* `Window.async_set_title(t)` → the same invocation, with `method.receiver = window_id`
* `Session.async_set_name(n)` → `invocation = 'iterm2.set_name(name: "<n>")'`, `method.receiver = session_id`
* Argument encoding (`util.iterm2_encode`): a string becomes `"` + s with `\`→`\\` and `"`→`\"` + `"`. Numbers use `str()`. Lists become `[a, b]`.
* Tab and window titles are **interpolated strings** (`\(session.path)` etc.). An empty string reverts to the automatic title.
  To set a literal title containing `\(`, escape the backslash.

### 4.13 Saved arrangements — `SavedArrangementRequest`
```
SavedArrangementRequest { optional string name = 1; optional Action action = 2 {RESTORE=0, SAVE=1, LIST=2}; optional string window_id = 3; }
SavedArrangementResponse { Status status = 1 {OK, ARRANGEMENT_NOT_FOUND, WINDOW_NOT_FOUND, REQUEST_MALFORMED}; repeated string names = 2; }
```
Arrangements store window, tab and pane geometry, profiles and working directories (iTerm2's own format, kept in prefs). They could serve as a fallback restore path.
Arrangement contents cannot be read through the API.

### 4.14 Other potentially useful requests
* `ReorderTabsRequest { repeated Assignment assignments = 3 {window_id = 1; repeated string tab_ids = 2;} }`. Can also move tabs between windows.
* `RestartSessionRequest { session_id = 1; only_if_exited = 2; }`
* `TmuxRequest { ListConnections | SendCommand{connection_id, command} | SetWindowVisible | CreateWindow{connection_id, affinity} }`
* `PreferencesRequest { repeated Request requests }` with `GetPreference{key}` / `SetPreference{key, json_value}`. **This can read prefs such as `OpenNoWindowsAtStartup` live through the API.**
* `MenuItemRequest { identifier, query_only }`. Can invoke menu items, e.g. "Window > Minimize" (identifier lookup needed).
* `ListProfilesRequest { properties, guids }`, `GetPromptRequest`/`ListPromptsRequest` (shell integration: cwd, command, and exit status per prompt).

## 5. Names: hand-set vs automatic

| Level | Hand-set source | Effective/auto |
|---|---|---|
| Session | `autoNameFormat` — interpolated string set by Edit Session > "Session Name", by a trigger, or by OSC 1 (icon title). It starts as the **profile name**, so "hand-set" means `autoNameFormat != profileName` (heuristic). `triggerName` is the last name set by a trigger. `terminalIconName` (OSC 0/1) and `terminalWindowName` (OSC 0/2) are program-set | `autoName` (evaluated autoNameFormat), `name` (as shown in the tab bar, e.g. `Profile (vim)`), `presentationName` (exactly as in the session title bar) |
| Tab | `titleOverrideFormat` (interpolated; set by "Edit Tab Title" or `tab.set_title`). Non-empty means hand-set | `titleOverride` (evaluated), `title` (final tab-bar title) |
| Window | `titleOverrideFormat` (set by "Edit Window Title" or `window.set_title`). Non-empty means hand-set | `titleOverride`, `title` (final window title bar) |

* To snapshot, store `titleOverrideFormat` (raw format, not evaluated) for tabs and windows, and `autoNameFormat` for sessions. To restore, call `iterm2.set_title(title:)` / `iterm2.set_name(name:)` with the stored format.
* `session.set_name` is "equivalent to editing the session's name manually in Edit Session", so it sets `autoNameFormat`.
* For tmux integration, tab titles map to tmux window names. Window titles have no tmux equivalent.

**tmux -CC detection**
* Tab: `ListSessionsResponse.Tab.tmux_connection_id` is non-empty. Also the tab variables `tmuxWindow` (window number), `tmuxWindowName` and `tmuxWindowTitle`.
* Session: variable `tmuxRole` is unset when not using tmux, `"gateway"` for the session running `tmux -CC`, and `"client"` for sessions that mirror tmux panes.
  Also `tmuxClientName`, `tmuxWindowPane`, `tmuxWindowPaneIndex`, `tmuxPaneTitle`, `tmuxWindowTitle`, `tmuxStatusLeft`, `tmuxStatusRight`.
* Lazarus should skip "client" sessions and the windows they live in, since tmux owns them, and record the gateway only.
* `TmuxRequest.ListConnections` → `{connection_id, owning_session_id}`.

## 6. Session variables (official list, documentation-variables.html)

The page documents the latest release. Items marked (3.7) may not exist in 3.6.10. Probe with `get: ["*"]` per session to confirm.

* **Name**: `autoNameFormat`, `autoName`, `name`, `presentationName`, `terminalIconName`, `terminalWindowName`, `triggerName`.
* **Terminal**: `columns`, `rows`, `commandLine` (foreground job and its args), `jobName`, `deepestJob` (3.7), `foregroundJobAncestors` (3.7?), `jobPid`,
  `pid` (root process, typically `login`), `effective_root_pid` (snake_case! the child of the root, or of ssh when using SSH integration), `processTitle`,
  `mouseReportingMode`, `parentSession`, `selection`, `selectionLength`, `termid` (e.g. `w0t1p0`), `tty`, `uname`, `shell`, `sshIntegrationLevel`,
  `homeDirectory`, `applicationKeypad`, `bellCount`, `showingAlternateScreen`, `isFloating` (3.7?), `isBroadcastSource`, `isLocalhost`.
* **Shell integration**: `hostname`, `lastCommand`, `path` (cwd; works without shell integration for local sessions), `username`.
* **Status**: `status` (3.7?). **Colors**: `colors.*` (3.7?).
* **Logging**: `autoLogId`, `creationTimeString`, `logFilename`.
* **tmux**: listed in §5. **References**: `iterm2`, `tab`, `user`.
* **Other**: `badge` (evaluated badge), `id` (session GUID), `profileName`, `mouseInfo`.
* **Tab**: `id`, `titleOverrideFormat`, `titleOverride`, `title`, `tmuxWindow`, `tmuxWindowTitle`, `tmuxWindowName`, `currentSession`, `window`, `iterm2`.
* **Window**: `id`, `title`, `titleOverride`, `titleOverrideFormat`, `currentTab`, `frame` (`[x,y,w,h]`), `style` (`normal`, `non-native full screen`, `native full screen`, `full-width top`, … `compact`, `accessory`), `number` (1-based), `isHotkeyWindow`, `iterm2`.
* **App (global)**: `appBundlePath`, `effectiveTheme`, `localhostName`, `pid`, `workingSessionCount`/`waitingSessionCount` (3.7?).

## 7. Preferences (read-only `defaults read com.googlecode.iterm2`, this machine)

| Key | Meaning | Value here |
|---|---|---|
| `EnableAPIServer` | Python API enabled (default NO) | **1** |
| `disable-automation-auth` file | "Allow all apps to connect" (root-owned file in App Support) | **absent**, so a cookie or the dialog is needed |
| `SetCookie` (advanced) | put `ITERM2_COOKIE` in new sessions' env | unset (NO) |
| `OpenArrangementAtStartup` | Startup policy "Open Default Window Arrangement" (computed NO if there are no arrangements) | unset (NO) |
| `OpenNoWindowsAtStartup` | Startup policy "Don't Open Any Windows" | unset (NO) |
| both NO | Startup policy "Use System Window Restoration Setting" | **active policy** |
| `RestoreWindowsToSameSpaces` | restore to original Spaces | unset (NO) |
| `NoSyncWindowRestoresWorkspaceAtLaunch` | temporary flag (set around Sparkle restarts) | 0 |
| `NoSyncIgnoreSystemWindowRestoration` | mirrors advanced `useRestorableStateController` (default YES): iTerm2 uses its own restorable-state DB (`~/Library/Application Support/iTerm2/SavedState`) | 1 |
| `NoSyncRestoreWindowsCount` | internal | 0 |
| `NSQuitAlwaysKeepsWindows` (iTerm2 domain or global `-g`) | system "Close windows when quitting an application" (inverted) | **unset in both domains**, which reads as NO, meaning close windows on quit |
| `AITermAPI` | unrelated (AI feature) | 2 |

Restoration logic (`iTermRestorableStateController.stateRestorationEnabled`):
state is saved and restored only if `NSQuitAlwaysKeepsWindows` is true (iTerm2 domain first, then global) **or** `[NSApp shouldRestoreStateOnNextLaunch]`.
The second case is true for logout/restart with "Reopen windows when logging back in" checked, or when the user quits with ⌥⌘Q-style "keep windows".
When restoration is disabled, iTerm2 erases its SavedState DB at quit and launch.
`OpenNoWindowsAtStartup` and `OpenArrangementAtStartup` only suppress or replace the **untitled default window**. In the 3.6.10 source they do **not** gate restorable-state restoration (no check in that path). Confirm this empirically.
To stop iTerm2 resurrecting windows so Lazarus owns restore, the safe per-app lever is `NSQuitAlwaysKeepsWindows=false` in the `com.googlecode.iterm2` domain, combined with `OpenNoWindowsAtStartup=true`.
On this machine the system setting already means a normal quit does not restore. Logout/restart with "Reopen windows" checked still would.
Do not write these without user consent.

## 8. Limits / caveats

* **Coordinates**: window frames are Cocoa global **points**, with origin at the bottom-left of the *primary* display (the one with the menu bar) and y up. Other displays can have negative x or y.
  There is no display or screen id in the API. Lazarus must map frames to displays itself (e.g. NSScreen frames from Go via cgo or `system_profiler`), and clamp when a display is missing.
  Note: the Python docstring says "bottom right" but the code means bottom-left (`NSWindow.frame`).
* `SetProperty frame` calls `[window setFrame:display:]` directly. macOS may constrain it to the visible screen. Setting a frame on a fullscreen window is IMPOSSIBLE or ignored, so set the frame first and fullscreen after.
  Fullscreen toggles are async and can `FAILED` if another window is mid-transition. Retry serially.
* **Spaces**: there is no API for the Space or desktop of a window. `RestoreWindowsToSameSpaces` applies only to the system restoration path.
* **Minimized**: not exposed (see 4.2).
* **Hotkey windows**: the window variable `isHotkeyWindow`. Skip these, or treat them specially.
* Pane sizes: `SessionSummary.frame` uses split-view-relative points. Restoring exact sizes means SetTabLayout with `grid_size` per leaf, and the tree must match.
* `CreateTabResponse.tab_id` is `int32`, but every other tab id is a `string`. Convert with `strconv.Itoa`.
* `GetProperty grid_size` is off by one (returns width-1/height-1); use ListSessions `grid_size`.
* Buried sessions are outside the window tree. Browser sessions (3.6 web browser panes) return zero `number_of_lines`.
* tmux client sessions cannot be split synchronously (`session_id` is empty in SplitPaneResponse) and are owned by the tmux server.
* Variable sets are restricted to `user.*`. Read-only variables can only change through their own mechanisms (set_name, set_title, profile properties).
* Each connection costs one single-use cookie, which means one AppleScript round-trip and possibly a one-time TCC Automation prompt. Keep one long-lived connection per Lazarus run.
