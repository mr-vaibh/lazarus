# Lazarus

Brings your terminal back after a hard power-off: every window, tab, split, the names you gave them, tmux
sessions, folders, environment, per-tab history, scrollback — and every Claude Code session resumed into its
**exact** conversation. Agents that were working carry on by themselves with a briefing about what was
interrupted. Idle agents stay idle. Dangerous commands are never re-run.

It is one small Go binary that reacts to events (no polling except an adaptive scrollback tick), runs as a
low-priority background service, and is designed to be invisible in Activity Monitor.

- **macOS:** iTerm2 + tmux (zsh first, bash supported).
- **Linux:** kitty or WezTerm + tmux; any other terminal through tmux-only mode.

## Install

```sh
make install            # builds and copies the binary to ~/.local/bin/lazarus
lazarus install         # service, Claude hooks, tmux + shell lines (backups first), then doctor
```

`install` edits, each with a timestamped backup in `~/.lazarus/backups/` and a clearly marked block:
`~/.claude/settings.json` (hooks, merged next to yours), `~/.tmux.conf` (one `source-file` line), `~/.zshrc`
(one `eval` line). It never changes power settings, iTerm2 preferences or editor config on its own.
`lazarus uninstall` reverts every file byte for byte (`--purge` also deletes saved state and Keychain entries).

After installing: open new tabs (old shells have no pane identity), and restart Claude sessions that were started
before install once (`lazarus status` lists them). Running tmux servers pick up the hooks on their next start
(or run `tmux source-file ~/.tmux.conf` yourself).

`lazarus doctor` checks everything and triggers the one-time approval prompts (macOS Automation for iTerm2,
iTerm2's "Allow API access", Keychain, notifications) while you're at the keyboard.

## Daily use

Nothing. After a crash, open iTerm2: the restore starts by itself. You get a notification:
*"Continuing 12 agents and restarting 5 processes in 20 s — `lazarus hold` to cancel"*, then a summary.

| Command | What it does |
|---|---|
| `lazarus status` | daemon health, last snapshot age, pending restore, warnings, budget readout |
| `lazarus restore [--dry-run]` | restore by hand (also works from any terminal if the iTerm2 API is blocked) |
| `lazarus hold` | during the grace period: don't auto-continue agents or restart programs |
| `lazarus run-all` | run every "ready to run" command from the last restore |
| `lazarus files` / `recover <file>` | files an agent was writing that look cut off; restore the last good version |
| `lazarus list` / `show [id]` | snapshots / a readable tree of one |
| `lazarus pause` / `resume` | stop/start capturing |
| `lazarus bench` | measure every resource budget |

What happens to each pane after a restore:

- **Claude, was working or waiting for you** → `claude --resume <same id> <same flags>` plus a briefing
  (last request, interrupted tool calls, killed subagents and background processes, possibly half-written files,
  removed git locks). A question/permission prompt comes back for you.
- **Claude, idle** → resumed; text you had typed but not sent is typed back (not sent).
- **Dev servers, watchers, `tail -f`, ssh, editors** → restarted automatically.
- **Dangerous commands** (`git push`, deploys, migrations, `rm`, `sudo`, …) → never re-run; a banner tells you.
- **Other commands cut off mid-run** → put on the command line, press Enter to run.

Configuration: `~/.lazarus/config.toml` (every key optional; see spec §15 — e.g. `auto_continue`,
`auto_continue_grace_s`, `auto_restart`, `never_auto`, `sleep_at_percent`). The briefing is
`~/.lazarus/continue-prompt.md`.

## Layer 0: don't die at all

At `sleep_at_percent` (default 3 %) on battery, Lazarus takes a final snapshot, shows a 30 s notification
(`lazarus hold` cancels) and puts the Mac to sleep. On Apple Silicon, sleep keeps memory powered and draws very
little, so everything stays alive for many hours to days — plug in and it's all still running. If the battery
then drains completely, the normal restore brings everything back.

## Tests only you can do

### Real power-off (acceptance test 2)
1. Have a realistic setup open: several iTerm2 windows/tabs, tmux with splits, a few Claude sessions (one working
   on a task, one idle with unsent text typed, one asking for permission), a dev server.
2. `lazarus status` → last snapshot is seconds old; note the counts.
3. Hold the power button until the Mac turns off. Boot, log in, open iTerm2.
4. **Passed if:** within ~10 s windows/tabs/splits/titles are back; tmux sessions are back (`tmux ls`); every Claude
   pane shows its own conversation; the working agent received the briefing and continues; the permission prompt is
   back; the idle one shows your unsent text; the dev server runs; `lazarus status` shows no warnings you can't
   explain. On low battery, the snapshot it restored was ≤ ~30 s old (`lazarus list`).

### Layer 0 drain test
1. Unplug at > 10 %, keep working; let the battery fall to 3 %.
2. **Passed if:** at 3 % you see "battery almost empty … sleeping in 30 s", and the Mac sleeps.
3. Leave it asleep for an hour, plug in, wake it: **passed if** every process is still alive (nothing restored).
4. Optional full drain: leave it asleep unplugged until it dies, charge, boot, open iTerm2 → the normal restore runs.

## Develop

`make build`, `make check` (gofmt/goimports, vet, staticcheck, golangci-lint, race tests, golden tests, hook
startup budget, Linux build, govulncheck). Integration tests (never touch your live tmux/terminal):
`LAZARUS_TEST_TMUX=1 go test -tags integration -run TestCrashScenario ./internal/app/` and
`LAZARUS_TEST_ITERM2=1 go test -tags integration ./internal/app/ ./internal/adapters/terminal/iterm2/`.
Architecture: [docs/architecture.md](docs/architecture.md). Decisions and verified facts: [DECISIONS.md](DECISIONS.md).
