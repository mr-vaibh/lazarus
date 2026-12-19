package restore

import (
	"fmt"
	"io"
	"strings"
)

// Print writes a human-readable plan: every tmux command, terminal action and pane script.
// It is the --dry-run output and the golden-test format.
func Print(w io.Writer, p *Plan) {
	fmt.Fprintf(w, "Restore plan for snapshot %s\n", p.SnapshotID)
	for _, m := range p.Mux {
		state := "start server"
		if m.Live {
			state = "server running: only missing parts"
		}
		fmt.Fprintf(w, "\n== tmux %s (%s)\n", m.Socket, state)
		for _, a := range m.Actions {
			line := "tmux -S " + Quote(m.Socket) + " " + QuoteArgs(a.Argv)
			if len(line) > 220 {
				line = line[:220] + "…"
			}
			fmt.Fprintln(w, "  "+line)
		}
	}
	if len(p.Terminal) > 0 {
		fmt.Fprintf(w, "\n== terminal\n")
		for _, a := range p.Terminal {
			fmt.Fprintln(w, "  "+describe(a))
		}
	}
	if len(p.Launches) > 0 {
		fmt.Fprintf(w, "\n== panes\n")
		for _, l := range p.Launches {
			fmt.Fprintf(w, "  [%s] %s (%s)\n", short(l.PaneUUID), l.Where, l.Kind)
			for _, s := range l.Script {
				fmt.Fprintln(w, "      "+clip(s))
			}
			for _, s := range l.Prompt {
				fmt.Fprintln(w, "    > "+clip(s))
			}
			if a := l.Agent; a != nil {
				mode := "resume (idle)"
				if a.Continue {
					mode = "resume + auto-continue"
					if a.Waiting {
						mode += " (was waiting for you)"
					}
				}
				fmt.Fprintf(w, "      claude %s: %s, batch %d at +%.1fs, transcript=%v\n", a.SessionID, mode, a.Batch, a.StartAt, a.Transcript)
				if a.UnsentInput != "" {
					fmt.Fprintf(w, "      type back unsent input: %q\n", clip(a.UnsentInput))
				}
			}
		}
	}
	s := p.Summary
	fmt.Fprintf(w, "\n== summary\n  %d windows, %d tabs, %d panes, %d tmux sessions, %d Claude sessions\n",
		s.Windows, s.Tabs, s.Panes, s.TmuxSess, s.Claude)
	list := func(name string, xs []string) {
		if len(xs) > 0 {
			fmt.Fprintf(w, "  %s (%d): %s\n", name, len(xs), strings.Join(xs, "; "))
		}
	}
	list("continue", s.Continued)
	list("needs you", s.NeedsYou)
	list("restart", s.Restarted)
	list("ready to run", s.Ready)
	list("never re-run", s.NeverAuto)
	list("already running", s.Reattached)
	if p.AskStale {
		fmt.Fprintf(w, "  crash is older than the auto-continue limit: agents are resumed but not continued\n")
	}
	for _, x := range p.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", x)
	}
	if len(p.Commands) > 0 {
		fmt.Fprintf(w, "\n== by hand, if the terminal can't be restored\n")
		for _, c := range p.Commands {
			fmt.Fprintln(w, "  "+c)
		}
	}
}

func clip(s string) string {
	s = strings.ReplaceAll(s, "\n", "⏎")
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

func describe(a TerminalAction) string {
	switch a.Kind {
	case TAWindow:
		f := ""
		if a.Frame != nil {
			f = fmt.Sprintf(" frame=%.0f,%.0f %.0fx%.0f", a.Frame.X, a.Frame.Y, a.Frame.W, a.Frame.H)
		}
		if a.Fullscreen {
			f += " fullscreen"
		}
		return fmt.Sprintf("new window %s (tab %s, session %s)%s: %s", a.Ref, a.Tab, a.Session, f, QuoteArgs(a.Command))
	case TATab:
		return fmt.Sprintf("new tab %s in %s (session %s): %s", a.Ref, a.Window, a.Session, QuoteArgs(a.Command))
	case TASplit:
		dir := "below"
		if a.Vertical {
			dir = "right of"
		}
		return fmt.Sprintf("split %s %s %s: %s", a.Session, dir, a.Of, QuoteArgs(a.Command))
	case TALayout:
		return fmt.Sprintf("set pane sizes in tab %s", a.Tab)
	case TASessionProps:
		return fmt.Sprintf("session %s props %+v", a.Session, *a.Props)
	case TATabTitle:
		return fmt.Sprintf("tab %s title %q", a.Tab, a.Title)
	case TAWindowTitle:
		return fmt.Sprintf("window %s title %q", a.Window, a.Title)
	case TASelectTab:
		return fmt.Sprintf("select tab %s", a.Tab)
	case TAFocus:
		return fmt.Sprintf("focus session %s", a.Session)
	case TAKeep:
		return fmt.Sprintf("keep %s (still open: %s) %s", a.Ref+a.Session, a.LiveID, a.Desc)
	}
	return a.Kind
}
