package kitty

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mr-vaibh/lazarus/internal/core/restore"
)

// applier maps plan refs (w1, t1, s1) to kitty ids while it creates objects.
type applier struct {
	a      *Adapter
	ids    map[string]string // ref → kitty id (os window, tab or window)
	tabOf  map[string]string // session ref → kitty tab id
	tabsIn map[string]string // window ref → one kitty tab id in that OS window
	splits map[string]bool   // kitty tab ids already switched to the splits layout
	errs   []error
}

// Apply implements ports.Terminal. Every action fails soft; the joined errors are returned.
func (a *Adapter) Apply(ctx context.Context, acts []restore.TerminalAction) error {
	_, err := a.ApplyRefs(ctx, acts)
	return err
}

// ApplyRefs is Apply that also returns the mapping from plan refs to live kitty ids.
func (a *Adapter) ApplyRefs(ctx context.Context, acts []restore.TerminalAction) (map[string]string, error) {
	p := &applier{a: a, ids: map[string]string{}, tabOf: map[string]string{}, tabsIn: map[string]string{}, splits: map[string]bool{}}
	if len(acts) == 0 {
		return p.ids, nil
	}
	if _, err := a.resolve(ctx); err != nil {
		return nil, err
	}
	for _, act := range acts {
		if ctx.Err() != nil {
			p.errs = append(p.errs, ctx.Err())
			break
		}
		if err := p.do(ctx, act); err != nil {
			p.errs = append(p.errs, fmt.Errorf("%s %s: %w", act.Kind, firstNonEmpty(act.Ref, act.Session, act.Tab), err))
		}
	}
	return p.ids, errors.Join(p.errs...)
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func (p *applier) id(ref string) (string, error) {
	if ref == "" {
		return "", errors.New("missing reference")
	}
	if v := p.ids[ref]; v != "" {
		return v, nil
	}
	return "", fmt.Errorf("unknown reference %q (creation failed?)", ref)
}

// paneOf extracts the pane uuid from a `lazarus pane-exec <uuid>` command.
func paneOf(cmd []string) string {
	for i := 0; i+2 < len(cmd); i++ {
		if cmd[i+1] == "pane-exec" {
			return cmd[i+2]
		}
	}
	return ""
}

// launch runs kitty's launch command and returns the new window id.
func (p *applier) launch(ctx context.Context, payload map[string]any, cmd []string) (string, error) {
	if cmd == nil {
		cmd = []string{}
	}
	payload["args"] = cmd
	if u := paneOf(cmd); u != "" {
		payload["var"] = []string{UserVarPane + "=" + u}
	}
	d, err := p.a.rc(ctx, "launch", payload)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(dataString(d))
	if _, err := strconv.Atoi(id); err != nil {
		return "", fmt.Errorf("launch returned %q", id)
	}
	return id, nil
}

// locate finds the tab and OS window of a kitty window.
func (p *applier) locate(ctx context.Context, wid string) (osw, tab string, err error) {
	oss, err := p.a.ls(ctx, map[string]any{"match": match(wid)})
	if err != nil {
		return "", "", err
	}
	for _, ow := range oss {
		for _, t := range ow.Tabs {
			for _, w := range t.Windows {
				if strconv.Itoa(w.ID) == wid {
					return strconv.Itoa(ow.ID), strconv.Itoa(t.ID), nil
				}
			}
		}
	}
	return "", "", fmt.Errorf("window %s not found after launch", wid)
}

func (p *applier) do(ctx context.Context, act restore.TerminalAction) error {
	switch act.Kind {
	case restore.TAKeep:
		if ref := firstNonEmpty(act.Ref, act.Session); ref != "" && act.LiveID != "" {
			p.ids[ref] = act.LiveID
		}
		return nil

	case restore.TAWindow:
		pl := map[string]any{"type": "os-window"}
		if act.Fullscreen {
			pl["os_window_state"] = "fullscreen"
		}
		wid, err := p.launch(ctx, pl, act.Command)
		if err != nil {
			return err
		}
		p.ids[act.Session] = wid
		osw, tab, err := p.locate(ctx, wid)
		if err != nil {
			return err
		}
		p.ids[act.Ref], p.ids[act.Tab] = osw, tab
		p.tabOf[act.Session], p.tabsIn[act.Ref] = tab, tab
		return nil // OS window position/size cannot be set remotely (and Wayland ignores it)

	case restore.TATab:
		in := p.tabsIn[act.Window]
		if in == "" {
			if v := p.ids[act.Window]; v != "" {
				in = p.liveTabIn(ctx, v)
			}
		}
		pl := map[string]any{"type": "tab"}
		if in != "" {
			pl["match"] = match(in) // the new tab opens in the OS window of this tab
		}
		wid, err := p.launch(ctx, pl, act.Command)
		if err != nil {
			return err
		}
		p.ids[act.Session] = wid
		_, tab, err := p.locate(ctx, wid)
		if err != nil {
			return err
		}
		p.ids[act.Ref], p.tabOf[act.Session] = tab, tab
		if p.tabsIn[act.Window] == "" {
			p.tabsIn[act.Window] = tab
		}
		return nil

	case restore.TASplit:
		of, err := p.id(act.Of)
		if err != nil {
			return err
		}
		tab := p.tabOf[act.Of]
		if tab != "" && !p.splits[tab] {
			// Nested splits need kitty's "splits" layout; the saved layout name is not part
			// of the plan, so restored multi-window tabs use splits.
			if _, err := p.a.rc(ctx, "goto-layout", map[string]any{"layout": "splits", "match": match(tab)}); err == nil {
				p.splits[tab] = true
			}
		}
		loc := "hsplit" // new window below
		if act.Vertical {
			loc = "vsplit" // side by side
		}
		pl := map[string]any{"type": "window", "location": loc, "next_to": match(of), "keep_focus": true}
		if tab != "" {
			pl["match"] = match(tab)
		}
		wid, err := p.launch(ctx, pl, act.Command)
		if err != nil {
			return err
		}
		p.ids[act.Session] = wid
		if tab != "" {
			p.tabOf[act.Session] = tab
		}
		return nil

	case restore.TALayout:
		return p.layout(ctx, act)

	case restore.TASessionProps:
		if act.Props == nil || act.Props.Name == "" {
			return nil // badge, colour, profile and font have no kitty equivalent per window
		}
		w, err := p.id(act.Session)
		if err != nil {
			return err
		}
		_, err = p.a.rc(ctx, "set-window-title", map[string]any{"match": match(w), "title": act.Props.Name})
		return err

	case restore.TATabTitle:
		t, err := p.id(act.Tab)
		if err != nil {
			return err
		}
		_, err = p.a.rc(ctx, "set-tab-title", map[string]any{"match": match(t), "title": act.Title})
		return err

	case restore.TAWindowTitle, restore.TAWindowFrame:
		return nil // no remote-control command sets OS window titles or frames

	case restore.TASelectTab:
		t, err := p.id(act.Tab)
		if err != nil {
			return err
		}
		_, err = p.a.rc(ctx, "focus-tab", map[string]any{"match": match(t)})
		return err

	case restore.TAFocus:
		s, err := p.id(act.Session)
		if err != nil {
			return err
		}
		_, err = p.a.rc(ctx, "focus-window", map[string]any{"match": match(s)})
		return err
	}
	return fmt.Errorf("unknown terminal action kind %q", act.Kind)
}

// liveTabIn returns a tab id of a live OS window (for TAKeep windows).
func (p *applier) liveTabIn(ctx context.Context, osw string) string {
	oss, err := p.a.ls(ctx, map[string]any{})
	if err != nil {
		return ""
	}
	for _, ow := range oss {
		if strconv.Itoa(ow.ID) == osw && len(ow.Tabs) > 0 {
			return strconv.Itoa(ow.Tabs[0].ID)
		}
	}
	return ""
}

// layout resizes windows towards their saved cell sizes (best effort: kitty resizes in
// relative increments, so this is one pass per axis).
func (p *applier) layout(ctx context.Context, act restore.TerminalAction) error {
	if act.Root == nil {
		return nil
	}
	tab, err := p.id(act.Tab)
	if err != nil {
		return err
	}
	oss, err := p.a.ls(ctx, map[string]any{"match_tab": match(tab)})
	if err != nil {
		return err
	}
	live := map[string]lsWindow{}
	for _, ow := range oss {
		for _, t := range ow.Tabs {
			for _, w := range t.Windows {
				live[strconv.Itoa(w.ID)] = w
			}
		}
	}
	leaves := act.Root.Leaves()
	var errs []error
	// The last leaf takes whatever space is left, so it is not resized.
	for i, s := range leaves {
		if i == len(leaves)-1 {
			break
		}
		wid := p.ids[s.ID]
		lw, ok := live[wid]
		if !ok {
			continue
		}
		if err := p.resize(ctx, wid, "horizontal", s.Cols-lw.Columns); err != nil {
			errs = append(errs, err)
		}
		if err := p.resize(ctx, wid, "vertical", s.Rows-lw.Lines); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *applier) resize(ctx context.Context, wid, axis string, delta int) error {
	if delta == 0 || wid == "" {
		return nil
	}
	_, err := p.a.rc(ctx, "resize-window", map[string]any{"match": match(wid), "axis": axis, "increment": delta})
	if err != nil && strings.Contains(err.Error(), "not resizable") {
		return nil
	}
	return err
}
