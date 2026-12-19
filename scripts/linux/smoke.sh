#!/bin/sh
# tmux-only smoke test: two sessions with splits on `tmux -L lazarus-test`, snapshot, kill the
# server, restore, compare sessions/windows/panes/cwd. Never touches any other tmux server.
set -eu
LZ=${LZ:-/work/lazarus}
export LAZARUS_HOME=/tmp/lazarus-test
SOCK="${TMUX_TMPDIR:-/tmp}/tmux-$(id -u)/lazarus-test"
export LAZARUS_TMUX_SOCKETS="$SOCK"
export SHELL=/bin/zsh TERM=xterm-256color
rm -rf "$LAZARUS_HOME"; mkdir -p "$LAZARUS_HOME"
printf 'terminal = "none"\nnetwork_wait_s = 1\n' > "$LAZARUS_HOME/config.toml"
mkdir -p /tmp/smoke/a /tmp/smoke/b/c /tmp/smoke/d
: > "$HOME/.zshrc"
T() { tmux -L lazarus-test -f /dev/null "$@"; }
cleanup() { T kill-server 2>/dev/null || true; }
trap cleanup EXIT

T new-session -d -s alpha -c /tmp/smoke/a -x 200 -y 50
T split-window -h -t alpha:0 -c /tmp/smoke/b
T new-window -t alpha -c /tmp/smoke/d -n logs
T new-session -d -s beta -c /tmp/smoke/b/c -x 200 -y 50
T split-window -v -t beta:0 -c /tmp/smoke/a
T split-window -h -t beta:0.1 -c /tmp/smoke/d
sleep 1
state() {
  T list-panes -a -F '#{session_name}:#{window_index}.#{pane_index} #{window_name} #{pane_current_path}' | sort
}
before=$(state)
echo "before:"; echo "$before"

"$LZ" snapshot
ls "$LAZARUS_HOME"/snapshots/ >/dev/null

T kill-server
sleep 1
if T list-sessions 2>/dev/null; then echo "server still alive"; exit 1; fi

"$LZ" restore --dry-run | head -40
"$LZ" restore --no-continue
sleep 2
after=$(state)
echo "after:"; echo "$after"
if [ "$before" != "$after" ]; then
  echo "MISMATCH"
  echo "$before" > /tmp/smoke.before; echo "$after" > /tmp/smoke.after
  diff /tmp/smoke.before /tmp/smoke.after || true
  exit 1
fi
echo "SMOKE OK: $(echo "$after" | wc -l) panes in $(T list-sessions | wc -l) sessions restored with cwd"
