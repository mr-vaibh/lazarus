// Package tmux implements the Multiplexer port: snapshot of every server with two tmux
// invocations per server, and restore by running planned commands.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	crand "crypto/rand"
	"encoding/hex"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

const sep = "\x1f"

// Adapter talks to tmux servers by socket path.
type Adapter struct {
	Bin string // tmux binary; default "tmux" from PATH
	// Sockets, if set, restricts Servers() to these socket paths (tests use -L lazarus-test).
	Sockets []string
	// IsSecretName decides which session environment variables are skipped.
	IsSecretName func(string) bool
	// LooksSecret decides which paste buffers are skipped.
	LooksSecret func(string) bool
	// buffer cache: socket → name → (created+size key → data); guarded by mu because the
	// daemon's restore worker and its collector share the adapter.
	mu       sync.Mutex
	bufCache map[string]map[string]cachedBuf
}

type cachedBuf struct {
	key  string
	data string
}

// New returns an adapter.
func New() *Adapter { return &Adapter{Bin: "tmux"} }

func (a *Adapter) bin() string {
	if a.Bin != "" {
		return a.Bin
	}
	return "tmux"
}

// Run runs tmux -S socket args... and returns stdout.
func (a *Adapter) Run(ctx context.Context, socket string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// -u: launchd gives the daemon no locale, and without UTF-8 tmux prints the \x1f field
	// separator (and any non-ASCII name or scrollback) as "_", so every list-* line failed to parse.
	cmd := exec.CommandContext(ctx, a.bin(), append([]string{"-u", "-S", socket}, args...)...) // #nosec G204 -- tmux with our args
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.Env = cleanEnv(os.Environ())
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("tmux %s: %w: %s", firstArg(args), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// cleanEnv removes variables that would make tmux think it's nested or leak pane identity
// into a new server's global environment.
func cleanEnv(env []string) []string {
	out := env[:0:0]
	for _, e := range env {
		if strings.HasPrefix(e, "TMUX=") || strings.HasPrefix(e, "TMUX_PANE=") ||
			strings.HasPrefix(e, "LAZARUS_PANE_UUID=") || strings.HasPrefix(e, "LAZARUS_RESTORE=") ||
			strings.HasPrefix(e, "LAZARUS_PANE_TTY=") {
			continue
		}
		out = append(out, e)
	}
	return out
}

func firstArg(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return a[0]
}

// SocketDirs returns where tmux sockets live for this user.
func SocketDirs() []string {
	uid := strconv.Itoa(os.Getuid())
	var dirs []string
	if d := os.Getenv("TMUX_TMPDIR"); d != "" {
		dirs = append(dirs, filepath.Join(d, "tmux-"+uid))
	}
	dirs = append(dirs, filepath.Join("/tmp", "tmux-"+uid))
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		dirs = append(dirs, filepath.Join(d, "tmux-"+uid))
	}
	return dirs
}

// Servers lists live tmux server sockets (stale sockets are skipped).
func (a *Adapter) Servers(_ context.Context) ([]string, error) {
	var cands []string
	if len(a.Sockets) > 0 {
		cands = a.Sockets
	} else {
		seen := map[string]bool{}
		for _, d := range SocketDirs() {
			ents, err := os.ReadDir(d)
			if err != nil {
				continue
			}
			for _, e := range ents {
				if e.Type()&os.ModeSocket == 0 || strings.HasPrefix(e.Name(), "lazarus-ref") ||
					strings.HasPrefix(e.Name(), "lazarus-test") || strings.HasPrefix(e.Name(), "lazarus-verify") {
					continue
				}
				p := filepath.Join(d, e.Name())
				if r, err := filepath.EvalSymlinks(p); err == nil {
					p = r
				}
				if !seen[p] {
					seen[p] = true
					cands = append(cands, p)
				}
			}
		}
	}
	var out []string
	for _, p := range cands {
		if SocketAlive(p) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// SocketAlive reports whether a tmux server answers on socket p.
func SocketAlive(p string) bool {
	c, err := net.DialTimeout("unix", p, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Formats. Every line starts with a record tag.
var (
	fmtSession = strings.Join([]string{"S", "#{session_id}", "#{session_name}", "#{session_created}",
		"#{session_last_attached}", "#{session_attached}", "#{session_grouped}", "#{session_group}"}, sep)
	fmtWindow = strings.Join([]string{"W", "#{session_name}", "#{window_id}", "#{window_index}", "#{window_name}",
		"#{window_layout}", "#{window_zoomed_flag}", "#{window_active}", "#{window_last_flag}", "#{window_linked}",
		"#{automatic-rename}", "#{window_width}", "#{window_height}"}, sep)
	fmtPane = strings.Join([]string{"P", "#{session_name}", "#{window_index}", "#{pane_id}", "#{pane_index}",
		"#{pane_title}", "#{pane_current_path}", "#{pane_pid}", "#{pane_tty}", "#{pane_active}", "#{scroll_position}",
		"#{pane_in_mode}", "#{history_size}", "#{cursor_y}", "#{pane_width}", "#{pane_height}", "#{pane_dead}"}, sep)
	fmtClient = strings.Join([]string{"C", "#{client_tty}", "#{client_session}", "#{client_control_mode}",
		"#{client_last_session}", "#{client_activity}"}, sep)
	fmtBuffer = strings.Join([]string{"B", "#{buffer_name}", "#{buffer_size}", "#{buffer_created}"}, sep)
)

// Snapshot captures one server: structure in one call, options/environment in a second.
func (a *Adapter) Snapshot(ctx context.Context, socket string) (model.MuxState, error) {
	out, err := a.Run(ctx, socket,
		"list-sessions", "-F", fmtSession, ";",
		"list-windows", "-a", "-F", fmtWindow, ";",
		"list-panes", "-a", "-F", fmtPane, ";",
		"list-clients", "-F", fmtClient, ";",
		"list-buffers", "-F", fmtBuffer)
	if err != nil && len(out) == 0 {
		return model.MuxState{}, err
	}
	st, bufs := ParseLists(socket, string(out))
	_ = a.fillOptions(ctx, &st) // options are best-effort
	a.fillBuffers(ctx, &st, bufs)
	return st, nil
}

type bufMeta struct{ name, key string }

// ParseLists parses the combined list-* output.
func ParseLists(socket, out string) (model.MuxState, []bufMeta) {
	st := model.MuxState{Socket: socket}
	sessIdx := map[string]int{}
	winIdx := map[string]map[int]int{}
	var bufs []bufMeta
	for _, ln := range strings.Split(out, "\n") {
		f := strings.Split(ln, sep)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "S":
			if len(f) < 8 {
				continue
			}
			s := model.MuxSession{ID: f[1], Name: f[2], Created: atoi64(f[3]), LastAttached: atoi64(f[4]),
				Attached: f[5] != "0" && f[5] != ""}
			if f[6] == "1" {
				s.Group = f[7]
			}
			sessIdx[s.Name] = len(st.Sessions)
			st.Sessions = append(st.Sessions, s)
		case "W":
			if len(f) < 13 {
				continue
			}
			si, ok := sessIdx[f[1]]
			if !ok {
				continue
			}
			w := model.MuxWindow{ID: f[2], Index: atoi(f[3]), Name: f[4], Layout: f[5], Zoomed: f[6] == "1",
				Active: f[7] == "1", Last: f[8] == "1", Linked: f[9] == "1", AutomaticRename: f[10] == "1" || f[10] == "on"}
			s := &st.Sessions[si]
			if winIdx[f[1]] == nil {
				winIdx[f[1]] = map[int]int{}
			}
			winIdx[f[1]][w.Index] = len(s.Windows)
			s.Windows = append(s.Windows, w)
		case "P":
			if len(f) < 17 {
				continue
			}
			si, ok := sessIdx[f[1]]
			if !ok {
				continue
			}
			wi, ok := winIdx[f[1]][atoi(f[2])]
			if !ok {
				continue
			}
			p := model.MuxPane{ID: f[3], Index: atoi(f[4]), Title: f[5], Cwd: f[6], PID: atoi(f[7]), TTY: f[8],
				Active: f[9] == "1", ScrollPos: atoi(f[10]), InMode: f[11] == "1", HistorySize: atoi(f[12]),
				CursorY: atoi(f[13]), Width: atoi(f[14]), Height: atoi(f[15]), Dead: f[16] == "1"}
			w := &st.Sessions[si].Windows[wi]
			w.Panes = append(w.Panes, p)
		case "C":
			if len(f) < 6 {
				continue
			}
			st.Clients = append(st.Clients, model.MuxClient{TTY: f[1], Session: f[2], ControlMode: f[3] == "1",
				LastSession: f[4], Activity: atoi64(f[5])})
		case "B":
			if len(f) < 4 {
				continue
			}
			bufs = append(bufs, bufMeta{name: f[1], key: f[2] + ":" + f[3]})
		}
	}
	// last-used session: the most recently attached
	var best int64 = -1
	for _, s := range st.Sessions {
		if s.LastAttached > best {
			best, st.LastSession = s.LastAttached, s.Name
		}
	}
	return st, bufs
}

func atoi(s string) int     { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }
func atoi64(s string) int64 { n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64); return n }

// fillOptions reads local (non-inherited) options and session environments in one tmux call.
// Local options are exactly the per-object overrides that differ from the global configuration.
func (a *Adapter) fillOptions(ctx context.Context, st *model.MuxState) error {
	var args []string
	marker := func(m string) { args = append(args, "display-message", "-p", "--", "\x1e"+m, ";") }
	seenWin := map[string]bool{}
	for _, s := range st.Sessions {
		t := s.ID // $N ids are exact and immune to odd session names
		marker("so" + sep + s.Name)
		args = append(args, "show-options", "-t", t, ";")
		marker("se" + sep + s.Name)
		args = append(args, "show-environment", "-t", t, ";")
		for _, w := range s.Windows {
			if seenWin[w.ID] {
				continue
			}
			seenWin[w.ID] = true
			marker("wo" + sep + w.ID)
			args = append(args, "show-options", "-w", "-t", w.ID, ";")
			for _, p := range w.Panes {
				marker("po" + sep + p.ID)
				args = append(args, "show-options", "-p", "-t", p.ID, ";")
			}
		}
	}
	marker("so-server")
	args = append(args, "show-options", "-s")
	out, err := a.Run(ctx, st.Socket, args...)
	if len(out) == 0 {
		return err
	}
	sess := map[string]*model.MuxSession{}
	win := map[string][]*model.MuxWindow{}
	pane := map[string]*model.MuxPane{}
	for i := range st.Sessions {
		s := &st.Sessions[i]
		sess[s.Name] = s
		for j := range s.Windows {
			w := &s.Windows[j]
			win[w.ID] = append(win[w.ID], w)
			for k := range w.Panes {
				pane[w.Panes[k].ID] = &w.Panes[k]
			}
		}
	}
	var cur func(k, v string)
	for _, ln := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(ln, "\x1e") {
			f := strings.SplitN(ln[1:], sep, 2)
			cur = nil
			switch {
			case f[0] == "so" && len(f) == 2:
				if s := sess[f[1]]; s != nil {
					cur = func(k, v string) { setMap(&s.Options, k, v) }
				}
			case f[0] == "se" && len(f) == 2:
				if s := sess[f[1]]; s != nil {
					cur = func(k, v string) {
						if a.IsSecretName != nil && a.IsSecretName(k) {
							return
						}
						setMap(&s.Env, k, v)
					}
				}
			case f[0] == "wo" && len(f) == 2:
				ws := win[f[1]]
				cur = func(k, v string) {
					for _, w := range ws {
						setMap(&w.Options, k, v)
					}
				}
			case f[0] == "po" && len(f) == 2:
				if p := pane[f[1]]; p != nil {
					cur = func(k, v string) { setMap(&p.Options, k, v) }
				}
			case f[0] == "so-server":
				cur = nil // server options need a reference server; not captured (DECISIONS.md)
			}
			continue
		}
		if cur == nil || ln == "" {
			continue
		}
		if strings.HasPrefix(ln, "-") && !strings.Contains(ln, " ") { // show-environment: removed var
			continue
		}
		k, v := ParseOptionLine(ln)
		if k == "" || ignoredOption[k] {
			continue
		}
		cur(k, v)
	}
	return err
}

// ignoredOption lists local options tmux sets by itself or that Lazarus restores separately.
var ignoredOption = map[string]bool{"automatic-rename": true, "default-size": true}

func setMap(m *map[string]string, k, v string) {
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
}

// ParseOptionLine parses "name value" from show-options or "NAME=value" from show-environment.
func ParseOptionLine(ln string) (string, string) {
	if i := strings.IndexByte(ln, '='); i > 0 && !strings.ContainsAny(ln[:i], " \t") {
		return ln[:i], ln[i+1:]
	}
	i := strings.IndexByte(ln, ' ')
	if i < 0 {
		return ln, ""
	}
	return ln[:i], Unquote(ln[i+1:])
}

// Unquote reverses tmux's option-value quoting (args_escape): optional '...' or "..." around a
// vis(3)-encoded string (VIS_OCTAL|VIS_CSTYLE: \\, \", \n, \t, \033, and \# / \~ for a leading
// special character). Verified against tmux 3.6a show-options output.
func Unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		v = v[1 : len(v)-1]
	}
	if !strings.Contains(v, "\\") {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c != '\\' || i+1 >= len(v) {
			b.WriteByte(c)
			continue
		}
		i++
		switch e := v[i]; e {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'v':
			b.WriteByte('\v')
		case 'f':
			b.WriteByte('\f')
		case 's':
			b.WriteByte(' ')
		default:
			if e >= '0' && e <= '7' {
				n, j := 0, i
				for ; j < len(v) && j < i+3 && v[j] >= '0' && v[j] <= '7'; j++ {
					n = n*8 + int(v[j]-'0')
				}
				b.WriteByte(byte(n))
				i = j - 1
				continue
			}
			b.WriteByte(e) // \\ \" \$ \# \~ \' and anything else: the character itself
		}
	}
	return b.String()
}

func (a *Adapter) fillBuffers(ctx context.Context, st *model.MuxState, bufs []bufMeta) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bufCache == nil {
		a.bufCache = map[string]map[string]cachedBuf{}
	}
	cache := a.bufCache[st.Socket]
	next := map[string]cachedBuf{}
	for _, b := range bufs {
		c, ok := cache[b.name]
		if !ok || c.key != b.key {
			out, err := a.Run(ctx, st.Socket, "show-buffer", "-b", b.name)
			if err != nil {
				continue
			}
			c = cachedBuf{key: b.key, data: string(out)}
		}
		next[b.name] = c
		if a.LooksSecret != nil && a.LooksSecret(c.data) {
			continue
		}
		st.Buffers = append(st.Buffers, model.MuxBuffer{Name: b.name, Data: c.data})
	}
	a.bufCache[st.Socket] = next
}

// Apply runs planned commands. Optional failures are ignored; other failures are collected
// and the rest still run (fail soft).
func (a *Adapter) Apply(ctx context.Context, socket string, acts []restore.MuxAction) error {
	var errs []error
	for _, act := range acts {
		if _, err := a.Run(ctx, socket, act.Argv...); err != nil && !act.Optional {
			errs = append(errs, fmt.Errorf("%s: %w", act.Desc, err))
		}
	}
	return errors.Join(errs...)
}

// SendKeys types text into a pane; literally, without Enter unless enter is set.
func (a *Adapter) SendKeys(ctx context.Context, socket, pane, text string, enter bool) error {
	if text != "" {
		if _, err := a.Run(ctx, socket, "send-keys", "-t", pane, "-l", "--", text); err != nil {
			return err
		}
	}
	if enter {
		_, err := a.Run(ctx, socket, "send-keys", "-t", pane, "Enter")
		return err
	}
	return nil
}

// PaneSig is a cheap change signature per pane (one call per server per tick, §7.5).
func (a *Adapter) PaneSigs(ctx context.Context, socket string) (map[string]string, error) {
	out, err := a.Run(ctx, socket, "list-panes", "-a", "-F", "#{pane_id} #{history_size} #{cursor_y} #{cursor_x}")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, ln := range strings.Split(string(out), "\n") {
		if i := strings.IndexByte(ln, ' '); i > 0 {
			m[ln[:i]] = ln[i+1:]
		}
	}
	return m, nil
}

// Capture returns the last n lines of a pane (history + screen), with trailing blank lines trimmed.
func (a *Adapter) Capture(ctx context.Context, socket, pane string, n int) (string, error) {
	out, err := a.Run(ctx, socket, "capture-pane", "-p", "-J", "-t", pane, "-S", "-"+strconv.Itoa(n))
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n") + "\n", nil
}

// CaptureMany captures the last n lines of several panes with ONE tmux invocation
// (§5 rule 5: one call per server per tick, never one per pane).
func (a *Adapter) CaptureMany(ctx context.Context, socket string, panes []string, n int) (map[string]string, error) {
	if len(panes) == 0 {
		return map[string]string{}, nil
	}
	var rnd [8]byte
	_, _ = crand.Read(rnd[:])
	marker := "\x1e" + "LZCAP" + hex.EncodeToString(rnd[:])
	var args []string
	for i, p := range panes {
		if i > 0 {
			args = append(args, ";")
		}
		args = append(args, "display-message", "-p", "--", marker+" "+p, ";",
			"capture-pane", "-p", "-J", "-t", p, "-S", "-"+strconv.Itoa(n))
	}
	out, err := a.Run(ctx, socket, args...)
	if len(out) == 0 {
		return nil, err
	}
	res := map[string]string{}
	cur := ""
	var b strings.Builder
	flush := func() {
		if cur != "" {
			res[cur] = strings.TrimRight(b.String(), "\n") + "\n"
		}
		b.Reset()
	}
	for _, ln := range strings.SplitAfter(string(out), "\n") {
		if strings.HasPrefix(ln, marker+" ") {
			flush()
			cur = strings.TrimSpace(strings.TrimPrefix(ln, marker+" "))
			continue
		}
		b.WriteString(ln)
	}
	flush()
	return res, err
}
