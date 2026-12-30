# Decisions

One short entry per decision and per [VERIFY] result. Newest facts win; the spec is v4 (final).
Machine verified on: macOS 27.0.1 (26A434), Apple Silicon (arm64), iTerm2 3.6.10, tmux 3.6a,
Claude Code 2.1.311, Go 1.27.3, zsh 5.9, bash 3.2 (macOS system bash).

## Project

- **D1 Repo location.** `~/Developer/lazarus` (the folder this build session was opened in), not `~/code/lazarus`.
  Module path `github.com/mr-vaibh/lazarus` (the GitHub repo the owner gave). Nothing is pushed.
- **D2 Binary location.** `make install` copies to `~/.local/bin/lazarus` (user-level, already on PATH). No system-wide install.

## [VERIFY] results — Claude Code (details: docs/research/claude-code.md, fixtures: testdata/claude/hooks/)

- **V1 Hook events.** SessionStart, SessionEnd, UserPromptSubmit, Stop, Notification, SubagentStop, PreToolUse,
  PostToolUse all exist. We also register **PostToolUseFailure** (a failed tool fires it *instead of* PostToolUse —
  without it a failed tool would stay "in flight") and **PostModelSwitch** (records `/model`).
  An unknown event name makes interactive Claude stop at a settings-warning dialog, so `install` only registers
  events known to the installed version.
- **V2 Payload fields.** `session_id`, `transcript_path`, `cwd`, `hook_event_name` everywhere; `permission_mode` on prompt/tool/stop
  events (not on SessionStart/End/Notification); `tool_use_id` on Pre/Post tool events (so parallel tools are keyed by it);
  Notification has `notification_type` (`permission_prompt`, `idle_prompt`, …); SubagentStop has `agent_id`, `agent_type`
  (internal helpers send `agent_type:""`, ignored).
- **V3 Subagent tool name** is `Agent` in hooks (older name `Task`; both handled). File-writing tools: Write, Edit, NotebookEdit
  (no MultiEdit in 2.1.311; still handled if it appears).
- **V4 Matcher.** Omitted matcher = all tools. Hooks are synchronous; default timeout 600 s; we set 5 s.
- **V5 Environment.** Hooks inherit claude's full environment (`LAZARUS_PANE_UUID`, `TMUX_PANE`, `ITERM_SESSION_ID`, …) and get
  `CLAUDE_PID`. The hook's parent is claude itself. Claude is a **native binary** (not node): argv is read directly.
- **V6 Resume.** `claude --resume <id>` keeps the same session id (`--fork-session` would change it). Interactive resume
  **accepts a prompt argument**, so the briefing is passed as `-- "<briefing>"` (no screen scraping needed).
  `-p --resume <id> "<prompt>"` works for headless runs.
- **V7 Permission mode is not restored by resume** → we record `permission_mode` from hooks and add `--permission-mode <m>`
  (omitted for `default`, and for `bypassPermissions` when `--dangerously-skip-permissions` is already in the flags).
  The model *is* restored by resume; we add `--model` only after a `/model` switch was seen (PostModelSwitch).
- **V8 `/clear`** fires SessionEnd(reason=clear) then SessionStart(source=clear) with a **new** id in the same process →
  the newest id wins (acceptance test 3). Power loss fires no SessionEnd.
- **V9 Transcripts** live at `~/.claude/projects/<slug>/<id>.jsonl`; we use the hook's `transcript_path` rather than computing the slug.

## [VERIFY] results — iTerm2 (details: docs/research/iterm2.md)

- **V10 API.** Websocket on the Unix socket `~/Library/Application Support/iTerm2/private/socket`, subprotocol
  `api.iterm2.com`, header `x-iterm2-library-version: python 2.13` accepted (protocol 1.11). TCP port 1912 is gone in 3.6.
  `api.proto` from tag v3.6.10 (proto2, no go_package) → Go code generated into `internal/adapters/terminal/iterm2/pb`.
- **V11 Auth.** `osascript -e 'tell application "iTerm2" to request cookie and key for app named "Lazarus"'`.
  Cookies are **single-use**: the daemon keeps one long-lived connection and redials with a fresh cookie.
  First use triggers macOS Automation consent and iTerm2's "Allow API access" — `lazarus doctor` triggers both on purpose.
- **V12 Names.** Hand-set tab/window titles = `titleOverrideFormat` (empty = automatic, so automatic titles stay automatic).
  Session "hand-set name" is a heuristic: `autoNameFormat` differs from the profile name.
- **V13 No minimized-window API** → minimised state is not restored. Window frames are global Cocoa points; no Space/display id
  (windows come back on the current Space, as the spec already accepts).
- **V14 New sessions run a command** via custom profile properties (`Custom Command`=Yes, `Command`=quoted argv): restored
  sessions run `lazarus pane-exec <uuid>`, which execs the login shell with the pane's identity. Pane sizes are set with
  SetTabLayout (tree must match the live tree exactly).
- **V15 iTerm2's own window restoration.** `NSQuitAlwaysKeepsWindows` is unset on this Mac and iTerm2 follows the system
  "Reopen windows" setting; `doctor` warns if iTerm2 would restore its own windows (double restore). Changing it needs `defaults write` → asked, not done.

## [VERIFY] results — tmux 3.6a

- **V16 Hooks.** All spec'd hook names exist; we also use `window-layout-changed`, `after-rename-window/session`, `pane-died`.
  Hooks use a fixed array index (`[77]`) so re-sourcing the config never duplicates them.
- **V17 `=name` exact-match targets are rejected** by several 3.6 commands ("no such session: =x"). Option/env queries use
  `$id`/`@id`/`%id`; restore commands use plain `name:index` targets.
- **V18 `new-session -e`** sets the *session* environment (inherited by every later pane) → restore immediately unsets
  `LAZARUS_PANE_UUID`/`LAZARUS_RESTORE` from the session environment. `new-session -x/-y` sets a local `default-size`
  option, which is ignored in option diffs.
- **V19 Option differences** = local options (`show -t`, `show -w -t`, `show -p -t`) — exactly the per-object overrides
  (e.g. `synchronize-panes`). Global runtime changes (`set -g` typed by hand after startup) and server options are **not**
  captured: that would need a reference server per config change; recorded as a known limit.
- **V20 Sockets.** `$TMUX_TMPDIR/tmux-<uid>`, `/tmp/tmux-<uid>` (`/private/tmp` on macOS), `$XDG_RUNTIME_DIR/tmux-<uid>`.

## [VERIFY] results — macOS

- **V21 Power.** IOKit power sources + `IORegisterForSystemPower` work (battery % and AC verified). There is no IOKit
  shutdown notification: launchd's SIGTERM at shutdown is treated as will-shutdown (final snapshot).
- **V22 Layer 0 on this Mac** (`pmset -g`): `hibernatemode 3`, `standby 1`. **Observed on 2026-12-23** (`pmset -g log`):
  asleep on battery, the Mac reached 1 % and macOS itself entered "Low Power Sleep" and **hibernated**; it woke
  "from Hibernate" on the charger with every process alive (no reboot). So on this Mac a full drain during sleep does
  *not* lose state — macOS writes memory to disk at the end. (Earlier wording here that Apple Silicon never hibernates
  was wrong.) Lazarus's own Layer 0 (final snapshot → 30 s cancellable notification → sleep at `sleep_at_percent`)
  covers the case where the Mac is *awake* and running down; asleep, the daemon doesn't run and macOS does the rest.
  No power setting is changed.
- **V23 fsync.** Go's `File.Sync` on macOS issues `F_FULLFSYNC` (flushes the drive cache, 10–30 ms). Atomic replace only needs
  ordering, so we use `F_BARRIERFSYNC` (fallback `fsync`) before rename and on the directory. Corruption is still impossible:
  every reader validates (checksummed blobs, JSON decode) and falls back to the previous snapshot.

## Design decisions

- **D3 Hook startup budget.** Measured on this Mac (Low Power Mode on): Go hello-world adds ~2.3 ms over `/usr/bin/true`;
  linking IOKit/CoreFoundation/Security adds ~2 ms of dyld time to **every** exec; `net/http`→`crypto/x509` links
  Security+CoreFoundation too. So: (a) the macOS frameworks are `dlopen`ed lazily (only the daemon pays), (b) the iTerm2
  client uses a small in-package RFC 6455 websocket instead of `coder/websocket` (allowed but not required; it pulled
  `net/http`). Binary 10 MB → 7.3 MB; hook run ≈ 5 ms on top of process creation (`make hookbench`).
- **D4 tmux hooks don't run Lazarus at all**: `run-shell -b "printf %s '#{socket_path}' > '<state>/dirty/tmux.<escaped socket>'"`
  — builtins only. The daemon watches the directory.
- **D5 Snapshot format.** `snapshots/<id>.json` is a small manifest; sections (`terminal`, `tmux/<socket>`, `panes`, `shells`,
  `programs`) are gzipped content-addressed blobs (sha256-verified on read), so an unchanged section is never written twice.
  Scrollback uses content-defined chunking (cuts at lines whose hash hits a pattern), so scrolling text reuses old chunks.
- **D6 Activity is saved by the hooks, snapshots are rate-limited.** Pane files are written by the Claude hook immediately
  (atomic, under flock). Structural changes snapshot after a 500 ms debounce; activity-only changes at most every 30 s.
  At restore, any pane/shell file newer than the snapshot copy (and older than the boot) replaces it, so the exact state at
  the crash is used. This keeps disk writes far under 5 MB/h with 20 busy agents.
- **D7 Empty snapshots are skipped** (no tmux server and no terminal): right after a reboot nothing useless is written.
- **D8 Pane identity across inheritance.** A tmux server started from a pane inherits that pane's `LAZARUS_PANE_UUID`.
  The shell keeps an inherited id only if `LAZARUS_PANE_TTY` equals its tty or it was given the id by a restore
  (`LAZARUS_RESTORE=<uuid>` *and* the restore script exists); otherwise it makes a new one.
- **D9 Restore scripts.** Each restored pane gets `state/restore/<uuid>.sh` (sourced by the shell snippet at startup:
  scrollback, cd, env, secrets via `eval "$(lazarus secret env)"`, aliases, functions, dirstack) and `<uuid>.prompt.sh`
  (sourced at the first prompt: tab history `fc -R`, then the program). Programs therefore run as normal foreground jobs.
- **D10 Claude launch.** The prompt script runs `eval "$(lazarus launch-cmd <uuid>)"`: it waits for its batch slot
  (4 per batch, 1.5 s apart), the grace period and the network, checks `hold`, records "continued once" **before** printing
  the command, refuses to start a session that is already running, and retries a claude that fails within 10 s twice.
- **D11 Auto-restart gate.** Auto-restart commands run as `if lazarus gate <uuid>; then <cmd>; else <put on command line>; fi`;
  `gate` waits for the grace period and fails if `lazarus hold` was run.
- **D12 The command line comes from the tab's own history** (last entry, when it matches the running job), so pipelines and
  quoting come back exactly; otherwise the job's argv is quoted.
- **D13 Unsent input** is parsed conservatively from the saved screen (Claude's input box between rule lines; Claude's
  placeholder "Try …" is ignored). Typed back with `tmux send-keys -l` (no Enter) once Claude's prompt is visible.
  Non-tmux panes: not typed back (no safe injection path without the terminal API in the pane's process) — known limit.
- **D14 Bash.** Full env capture needs bash ≥ 4.4 (`${var@a}`); macOS bash 3.2 saves cwd, dirstack and history only.
  Bash never captures aliases/functions (no fork-free way to list them each prompt). Bash has no command-line pre-fill:
  "ready to run" commands go into history (press ↑ Enter).
- **D15 Secrets in shells** are detected by name (`secret_name_patterns`) and only pushed to the secret store when the value
  changes after startup (one background fork). Values set by rc files at startup aren't stored: the rc sets them again.
- **D16 Same-boot terminal crash vs clean quit.** iTerm2 sends session-terminated notifications on a clean quit; an abrupt
  socket drop means a crash. Crash → restore the terminal from the last terminal-running snapshot (planner reattaches live
  tmux/claude); clean quit → `restore_on_clean_quit` (ask = notification).
- **D17 Journal max file size** in the hook is fixed at 50 MB (reading config.toml would cost hook time); `journal_max_file_mb`
  is honoured by the daemon's pruning only.
- **D19 Power events via notify(3), not IOKit.** Loading CoreFoundation+IOKit adds ~8 MB of (shared) RSS to the daemon,
  which alone breaks the 15 MB budget. powerd posts `com.apple.system.powersources.percent` (state = percent | AC bit 16 |
  valid bit 19 — verified against IOKit), `…powersources.source` and `com.apple.powermanagement.systempowerstate`;
  libSystem's `notify_register_file_descriptor` delivers them with zero CF. Trade-off: macOS doesn't wait for us before
  sleeping, so the snapshot on sleep is best effort (ticks get faster as the battery drops, and Layer 0 takes its final
  snapshot *before* asking for sleep). IOKit is loaded only to call `IOPMSleepSystem` at the Layer 0 threshold.
  Keychain access also happens only in short-lived child processes (`lazarus secret …`), never in the daemon.
- **D20 Nested claude.** A `claude -p` started by an agent's Bash tool inherits the pane identity; the hook ignores events
  whose `CLAUDE_PID` descends from the pane's live claude, so the interactive session is never replaced.
- **D21 Pane identity uses `LAZARUS_PANE_PID`** (not the tty): an inherited id is kept only by the same process (`exec zsh`)
  or when a restore hands it over. Nested shells (`zsh`, `poetry shell`) get their own id.
- **D22 Briefing is sent once.** `launch-cmd` retries a failing claude without the briefing; continued agents start in
  batches *after* the grace period; the launch file is consumed only when the command is printed (a Ctrl-C during the
  waits can be retried).
- **D23 One tmux call per server per tick for scrollback**: changed panes are captured in a single chained invocation.
- **D24 Hook-free tmux errors.** The tmux hook redirects stderr and ends with `true`, so a missing state dir never puts an
  error into a pane; `uninstall` also removes the hooks from running servers (`set-hook -gu …[77]`).
- **D25 settings.json** is re-encoded without HTML escaping (other tools' `&&`/`>` stay as written); installing from a new
  binary path replaces old Lazarus hook groups instead of adding a second set.
- **D26 Go toolchain** pinned to 1.27.5 in go.mod (`toolchain`) for the encoding/json fix GO-2026-7038 (govulncheck); Go
  downloads it into the module cache — nothing installed system-wide.
- **D27 Terminal title churn.** In real use (2026-12-23) the daemon took ~190 snapshots/h and 22 s CPU/h because Claude
  Code animates the tab title while it works and every change was treated as a layout change. Fix: automatic session
  names are not saved (they're never restored), the iTerm2 adapter monitors only hand-set titles, and focus/title/cwd
  events are batched like agent activity (≤ 1 snapshot per 30 s). Layout, new/closed sessions stay immediate.
- **D28 First real power-off (2026-12-30): what failed and the fixes.** The battery ran out; on boot Lazarus restored
  the iTerm2 window (6 named tabs) but resumed only 1 of 11 Claude sessions and none of the 5 tmux windows.
  1. *tmux was never saved.* launchd starts the daemon without a locale; without UTF-8, tmux prints the `\x1f` field
     separator (and any non-ASCII) as `_`, so every `list-*` line failed to parse and every snapshot recorded zero
     sessions without an error. Tests and CI ran with a UTF-8 locale. Fix: every tmux call passes `-u`; regression test
     `TestSnapshotWithoutLocale` runs tmux with no locale.
  2. *Sessions started before install were not resumable* (only a status line warned). Claude Code keeps a per-process
     registry, `~/.claude/sessions/<pid>.json` (`pid`, `sessionId`, `cwd`, `startedAt`, `kind`, `status` busy|idle;
     verified on 2.1.311). Merge now looks up any foreground claude without a pane file there (also under a wrapper such
     as `zsh -c "claude …"`), guarded by start time against pid reuse; the permission mode comes from argv, else the
     newest `permissionMode` in the transcript. Hooks remain the primary source (activity detail, nested-claude rules).
  3. *Panes without shell integration were dropped* (no id, no folder, no program). They now get a stable id derived
     from their location (tmux socket+pane, terminal session id) and their folder is restored from the tmux/terminal
     cwd. Side effect: a manual restore in the same boot recognises them as live instead of duplicating them.
  4. *UUIDs were masked* as "random tokens" in saved commands (`claude --resume [REDACTED]`); canonical UUIDs are ids,
     not secrets, and are now kept.
  5. *Layer 0 sleep was refused*: `pmset sleepnow` from the daemon failed three times with `0xe00002e2`
     (kIOReturnNotPermitted) at 1–2 % while a long-running `caffeinate -di` held idle-sleep assertions; the Mac then ran
     flat. Open: needs a supervised test on the user's Mac (it sleeps the machine).
- **D18 Linux:** see the Linux section (added with milestones 11–13).
