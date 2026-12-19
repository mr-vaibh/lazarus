# Lazarus architecture

Kept in sync with spec §7–§8. Decisions and verified facts are in [DECISIONS.md](../DECISIONS.md).

## Processes and event flow

```
 Claude Code ──hook──► lazarus hook claude <Event>   (fast path in main.go; flock + atomic write)
                         └─► state/panes/<uuid>.json, journal/ (file versions for Write/Edit/NotebookEdit)
 zsh/bash prompt ──────► builtins only: state/shell/<uuid>.env (on change), state/history/<uuid> (per command)
 tmux set-hook ────────► run-shell printf > state/dirty/tmux.<socket>      (no Lazarus process at all)
 iTerm2 API ───────────► notifications over one long-lived websocket (daemon)
 notify(3) / UPower+logind ► battery %, AC, sleep/wake (macOS: no CoreFoundation in the daemon)
 kqueue / inotify ─────► state/panes, state/shell, state/dirty, terminal API socket
                                   │
                                   ▼
              lazarus daemon (launchd ProcessType=Background, Nice 10 / systemd user unit)
              one event-loop goroutine owns all state; one re-armed timer
              ├─ snapshot.Engine: 500 ms debounce; activity-only changes ≤ 1 per 30 s
              ├─ Collector: only dirty sections are queried (tmux: 2 calls per server; terminal: 1 batch)
              │    → snapshot.Merge (§7.4) → fs.Store.Save (content-addressed sections, skip if unchanged)
              ├─ scrollback tick (adaptive §7.5): per server one `list-panes` signature call;
              │    capture only changed panes; content-defined chunks
              ├─ power: final snapshot on will-sleep / AC change / SIGTERM; Layer 0 at sleep_at_percent
              └─ terminal API appears + pending snapshot → Restore
```

Hooks never talk to the daemon; they write small files atomically. The daemon can restart at any time.

## Packages (spec §8.1–8.2)

| Package | Role |
|---|---|
| `cmd/lazarus` | `main`: hook/notify fast path, then `internal/app` |
| `internal/app` | composition root and every command (daemon, restore, launch-cmd, gate, pane-exec, install, doctor, bench, …) |
| `internal/core/model` | Snapshot, Window/Tab/SplitNode/TermSession, MuxState, PaneRecord, ClaudeSession, Activity, ShellState; schema version + `Upgrade` |
| `internal/core/snapshot` | `Merge` (what runs in each pane), `Engine` (dirty sections, debounce) |
| `internal/core/restore` | `BuildPlan(snapshot, live, options, world) → Plan` (pure), `Print` (dry-run / golden format) |
| `internal/core/resume` | program classifier (auto_restart / never_auto / ready), briefing renderer, secret masking |
| `internal/core/policy` | config + validation, tick intervals, pending rules, once-per-crash decision |
| `internal/core/ports` | interfaces: Terminal, ScrollReader, Multiplexer, Agent, Shell, Power, Secrets, FSWatch, Cloner, Procs, Service, Notifier, System |
| `internal/adapters/terminal/{iterm2,kitty,wezterm}` | terminal APIs (iTerm2: generated protobuf + in-package websocket) |
| `internal/adapters/mux/tmux` | snapshot (list-* + local options/env), apply, send-keys, scrollback capture |
| `internal/adapters/agent/claudecode` | hook payload parsing, activity state machine, argv normalisation, resume command |
| `internal/adapters/shell/{zsh,bash,shellstate}` | embedded init scripts, state-file parser, restore commands |
| `internal/platform/{darwin,linux,fake}` | OS adapters (cgo only in darwin, frameworks dlopen'ed lazily); in-memory fakes |
| `internal/store/fs` | atomic writes (barrier fsync), flock, snapshot ring buffer, blob + scroll store, file journal |
| `internal/hook` | the hook fast path (imports only model, store, claudecode) |
| `internal/log` | slog JSON lines, 5 MB × 3 rotation |

## On-disk state (macOS `~/.lazarus`, Linux XDG; `LAZARUS_HOME` overrides)

```
config.toml continue-prompt.md tmux.conf
state/panes/<uuid>.json      Claude session + activity per pane (hook)
state/shell/<uuid>.env       shell state (prompt hook)          state/history/<uuid>   per-tab history
state/restore/               per-pane restore scripts, session.json (grace timing), continued.json
state/dirty/                 tmux dirty flags
snapshots/<id>.json          manifest   snapshots/blobs/  sections   snapshots/scroll/  scrollback chunks
latest  pending              pointers ("pending" is tested by the shell with a builtin)
journal/ runs/ restore-log/ backups/ lazarus.log status.json daemon.lock restore.lock
```

Every directory is 0700, every file 0600. Secrets only in Keychain / Secret Service (`lazarus/<uuid>/<VAR>`).

## Restore

1. Pick the snapshot: `--from`, else the **pending** one (newest from a previous boot, unrestored; up to 3 older ones of
   that boot are protected as fallbacks if it's corrupt), else (by hand) the newest of this boot.
2. Overlay pane/shell files written after the snapshot but before the boot.
3. Gather the live state (tmux servers, terminal windows by pane UUID, live claude processes with a pid-reuse guard).
4. After-crash checks: stale `.git/*.lock` (older than boot, no git running) removed; journal check for damaged files.
5. `BuildPlan` → tmux commands per server (only what's missing), terminal actions (refs w1/t1/s1, kept live tabs),
   per-pane launches. `--dry-run` prints it.
6. Execute: write per-pane scripts → tmux → terminal → mark restored → summary notification. Programs start when each
   shell sources its prompt script: Claude via `launch-cmd` (batches, grace, hold, network wait, once-per-crash),
   auto-restart via `gate`, ready-to-run on the command line, never_auto as a banner.

## Testing

- Unit + golden tests (core), fuzz tests (parsers), fakes for the daemon (`internal/app/daemon_test.go`).
- Live adapters: iTerm2 integration test (own window only), launchd test (own label), Keychain test (own service).
- `scripts/test-env.sh up|down`, `scripts/crash-scenario.sh`: real tmux on `-L lazarus-test`, `LAZARUS_HOME=/tmp/lazarus-test`,
  fake `claude` that emits real hook events.
- `make check`: gofmt/goimports, vet, staticcheck, golangci-lint, `go test -race`, golden, hook startup budget, Linux build, govulncheck.
