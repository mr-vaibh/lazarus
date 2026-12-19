#!/bin/sh
# Isolated test environment (§20): LAZARUS_HOME=/tmp/lazarus-test, tmux -L lazarus-test,
# a fake $HOME for config edits. Never touches the live tmux server, terminal or Claude.
# Usage: scripts/test-env.sh up|down|env
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN="$ROOT/bin/lazarus"
export LAZARUS_HOME=/tmp/lazarus-test
FAKE_HOME=$LAZARUS_HOME/home
SOCK=$(tmux -L lazarus-test display -p '#{socket_path}' 2>/dev/null || echo "/private/tmp/tmux-$(id -u)/lazarus-test")
case "${1:-}" in
up)
  mkdir -p "$LAZARUS_HOME" "$FAKE_HOME"
  chmod 700 "$LAZARUS_HOME"
  printf 'terminal = "none"\nauto_continue_grace_s = 2\nnetwork_wait_s = 2\nclaude_launch_gap_s = 0.5\n' > "$LAZARUS_HOME/config.toml"
  : > "$FAKE_HOME/.zshrc"; : > "$FAKE_HOME/.tmux.conf"
  "$BIN" install --user-home "$FAKE_HOME" --no-service --no-doctor
  ;;
down)
  tmux -L lazarus-test kill-server 2>/dev/null || true
  rm -rf "$LAZARUS_HOME"
  ;;
env)
  echo "export LAZARUS_HOME=$LAZARUS_HOME LAZARUS_TMUX_SOCKETS=$SOCK ZDOTDIR=$FAKE_HOME"
  ;;
*) echo "usage: $0 up|down|env" >&2; exit 2;;
esac
