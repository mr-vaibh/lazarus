package app

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ordered is a JSON object that keeps its key order, so editing ~/.claude/settings.json
// changes only the keys we touch.
type ordered struct {
	keys []string
	vals map[string]json.RawMessage
}

func parseOrdered(b []byte) (*ordered, error) {
	o := &ordered{vals: map[string]json.RawMessage{}}
	if len(bytes.TrimSpace(b)) == 0 {
		return o, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("not a JSON object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, dup := o.vals[k]; !dup {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = v
	}
	return o, nil
}

func (o *ordered) get(k string) (json.RawMessage, bool) { v, ok := o.vals[k]; return v, ok }

func (o *ordered) set(k string, v json.RawMessage) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *ordered) del(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *ordered) marshal() json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(marshalRaw(k))
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes()
}

// pretty indents with two spaces (Claude Code's own format) and a trailing newline.
func pretty(raw []byte) []byte {
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return raw
	}
	out.WriteByte('\n')
	return out.Bytes()
}

// hookGroup is one matcher group in Claude Code settings.
type hookGroup struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

const hookMarker = " hook claude "

// marshalRaw encodes without HTML escaping, so the user's commands (&&, >, <) stay as written.
func marshalRaw(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

// addClaudeHooks merges our hook groups into settings JSON (idempotent). Hook groups of an
// older install from a different binary path are replaced, so events never run twice.
func addClaudeHooks(settings []byte, bin string, events []string) ([]byte, bool, error) {
	if stripped, changed, err := removeOtherLazarusHooks(settings, bin); err == nil && changed {
		next, _, err := addClaudeHooks(stripped, bin, events)
		return next, true, err
	}
	root, err := parseOrdered(settings)
	if err != nil {
		return nil, false, fmt.Errorf("~/.claude/settings.json is not valid JSON: %w", err)
	}
	hooksRaw, _ := root.get("hooks")
	hooks, err := parseOrdered(hooksRaw)
	if err != nil {
		return nil, false, fmt.Errorf("settings hooks: %w", err)
	}
	changed := false
	for _, ev := range events {
		var groups []json.RawMessage
		if raw, ok := hooks.get(ev); ok {
			if err := json.Unmarshal(raw, &groups); err != nil {
				return nil, false, fmt.Errorf("settings hooks.%s: %w", ev, err)
			}
		}
		cmd := shellQuoteSingle(bin) + hookMarker + ev
		found := false
		for _, g := range groups {
			if bytes.Contains(g, []byte(jsonEsc(cmd))) {
				found = true
			}
		}
		if found {
			continue
		}
		g := marshalRaw(hookGroup{Hooks: []hookCommand{{Type: "command", Command: cmd, Timeout: 5}}})
		groups = append(groups, g)
		b := marshalRaw(groups)
		hooks.set(ev, b)
		changed = true
	}
	if !changed {
		return settings, false, nil
	}
	root.set("hooks", hooks.marshal())
	return pretty(root.marshal()), true, nil
}

// removeOtherLazarusHooks removes lazarus hook groups that point at a different binary.
func removeOtherLazarusHooks(settings []byte, bin string) ([]byte, bool, error) {
	return removeHooksIf(settings, func(g hookGroupRaw) bool {
		return g.isLazarus() && !bytes.Contains([]byte(g.g.Hooks[0].Command), []byte(shellQuoteSingle(bin)+hookMarker))
	})
}

// removeClaudeHooks removes every hook group whose command is a lazarus hook.
func removeClaudeHooks(settings []byte) ([]byte, bool, error) {
	return removeHooksIf(settings, hookGroupRaw.isLazarus)
}

func removeHooksIf(settings []byte, drop func(hookGroupRaw) bool) ([]byte, bool, error) {
	root, err := parseOrdered(settings)
	if err != nil {
		return nil, false, err
	}
	hooksRaw, ok := root.get("hooks")
	if !ok {
		return settings, false, nil
	}
	hooks, err := parseOrdered(hooksRaw)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for _, ev := range append([]string(nil), hooks.keys...) {
		var groups []hookGroupRaw
		if err := json.Unmarshal(hooks.vals[ev], &groups); err != nil {
			continue
		}
		var keep []json.RawMessage
		for _, g := range groups {
			if drop(g) {
				changed = true
				continue
			}
			keep = append(keep, g.raw)
		}
		if len(keep) == 0 {
			hooks.del(ev)
			continue
		}
		hooks.set(ev, marshalRaw(keep))
	}
	if !changed {
		return settings, false, nil
	}
	if len(hooks.keys) == 0 {
		root.del("hooks")
	} else {
		root.set("hooks", hooks.marshal())
	}
	return pretty(root.marshal()), true, nil
}

type hookGroupRaw struct {
	raw json.RawMessage
	g   hookGroup
}

func (h *hookGroupRaw) UnmarshalJSON(b []byte) error {
	h.raw = append([]byte(nil), b...)
	return json.Unmarshal(b, &h.g)
}

func (h hookGroupRaw) isLazarus() bool {
	if len(h.g.Hooks) == 0 {
		return false
	}
	for _, c := range h.g.Hooks {
		if !bytes.Contains([]byte(c.Command), []byte(hookMarker)) || !bytes.Contains([]byte(c.Command), []byte("lazarus")) {
			return false
		}
	}
	return true
}

func jsonEsc(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

func shellQuoteSingle(s string) string {
	return "'" + string(bytes.ReplaceAll([]byte(s), []byte("'"), []byte(`'\''`))) + "'"
}

// semanticallyEqual compares two JSON documents ignoring formatting.
func semanticallyEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}
