# Claude Code facts for Lazarus (verified 2026-12-19)

Installed: `claude` 2.1.311 (`/opt/homebrew/bin/claude` -> `/opt/homebrew/Caskroom/claude-code/2.1.311/claude`), macOS arm64.
Docs: https://code.claude.com/docs/en/hooks (the docs describe features up to at least v2.1.348, NEWER than the installed 2.1.311. Where they differ, trust the empirical result and gate on version).

Empirical method: throwaway hook `/private/tmp/claude-502/lazarus-verify/hook.sh` dumps stdin, env var names, a few env values and the ps ancestry. It was registered for every event through `--settings /private/tmp/claude-502/lazarus-verify/settings.json --setting-sources project`, so the user's own hooks did not run. Headless runs used `-p --model haiku`. Interactive runs used an ISOLATED tmux server (`tmux -L lazarus-verify`, since killed). The user's tmux server was never touched.
Captured payloads (home dir rewritten to `/Users/example`): `testdata/claude/hooks/*.json`. `claude --help`: `docs/research/claude-help.txt`.

---

## 1. Hook events, config format, sync/async, timeouts

**Valid event names in 2.1.311.** This list is the CLI's own validation message, printed when an unknown event was configured:
`PreToolUse, PostToolUse, PostToolUseFailure, PostToolBatch, Notification, UserPromptSubmit, UserPromptExpansion, SessionStart, SessionEnd, Stop, StopFailure, SubagentStart, SubagentStop, PreCompact, PostCompact, PreModelSwitch, PostModelSwitch, PermissionRequest, PermissionDenied, Setup, TeammateIdle, TaskCreated, TaskCompleted, Elicitation, ElicitationResult, ConfigChange, WorktreeCreate, WorktreeRemove, InstructionsLoaded, CwdChanged, FileChanged, DirectoryAdded, MessageDisplay`
- `Interrupt` is in the docs but is **rejected by 2.1.311**. The docs say it "Requires Claude Code v2.1.335 or later". The CLI printed: `Unknown hook event "Interrupt" was ignored`. (Confidence: high)
- **WARNING:** an unknown event in a settings file makes an **interactive** startup show a blocking "Settings Warning" dialog (Continue / Fix with Claude / Exit). This would stall an unattended resume. Lazarus must only register events the installed version knows. Check `claude --version`, or keep to the safe core set. In `-p` mode the problem is only printed to stderr. (high)
- All 8 planned events exist. Other relevant ones: `PostToolUseFailure` (a failed tool fires this INSTEAD of PostToolUse), `PostToolBatch`, `SubagentStart`, `PermissionRequest`, `PreCompact`/`PostCompact`, `PreModelSwitch`/`PostModelSwitch` (v2.1.251+), `ConfigChange`, `CwdChanged`, `StopFailure`.

**Settings format** (docs):
```json
{"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "/path/hook", "timeout": 600, "async": false}]}]}}
```
- Matcher: docs say `"*"`, `""`, or omitted | Match all. Letters, digits, `_ - , |` and spaces make an exact or `|` list match. Any other character makes it an unanchored JS regex. On events without matcher support, a matcher "is silently ignored". Empirically, entries with NO matcher fired for every tool. (high)
- Execution: "The `command` string is passed to a shell: `sh -c` on macOS and Linux". If `args` is present, the hook runs in exec form with no shell.
- Sync vs async: hooks are synchronous by default (the turn waits). `"async": true` means "runs in the background without blocking". `asyncRewake` also exists. Matching hooks for one event "run in parallel". With `-p`, any async hooks still running are killed at teardown.
- Timeouts (docs): command hooks default to **600 s**. UserPromptSubmit/PreModelSwitch/PostModelSwitch default to 30 s. **SessionEnd hooks share a 1.5 s budget.** A per-hook `timeout` can raise it to 60 s, or set `CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS`. For Lazarus, the SessionEnd hook must be very fast, for example by appending a line to a file. (high)

## 2. Stdin payloads (empirical, 2.1.311)

Common fields: `session_id`, `transcript_path`, `cwd`, `hook_event_name`. Most events also carry `prompt_id`, `permission_mode` and `effort: {"level": "medium"}`. Interactive sessions add `scratchpad_dir`.
`permission_mode` is **present** on UserPromptSubmit, Pre/PostToolUse, PostToolUseFailure, PostToolBatch, Stop, SubagentStop and PermissionRequest. It is **absent** on SessionStart, SessionEnd, Notification, SubagentStart, ConfigChange, Pre/PostModelSwitch. Observed values: `auto`, `default` (the UI calls this "manual mode"), `acceptEdits`. The docs list `default|plan|acceptEdits|auto|dontAsk|bypassPermissions`. (high)

| Event | Event-specific fields observed |
|---|---|
| SessionStart | `source`: `startup` / `clear` / `resume` (docs add `compact`, `fork`). `model` appears on interactive startup (`claude-haiku-5-5`) but is missing on clear, on resume and on headless startup. Resume adds `seconds_since_last_response`, `context_tokens`, `prompt_cache_likely_expired`, `estimated_cache_write_usd`. |
| SessionEnd | `reason`: observed `other` (end of `-p` run), `clear`, `prompt_input_exit` (`/exit`). Docs add `resume`, `logout`. |
| UserPromptSubmit | `prompt` (full text), `prompt_id`, `permission_mode` |
| PreToolUse | `tool_name`, `tool_input`, `tool_use_id` (`toolu_...`, confirmed present) |
| PostToolUse | `tool_name`, `tool_input`, `tool_response` (structured object, for example Write gives `{type:"create", filePath, content, structuredPatch, originalFile, userModified}`), `tool_use_id`, `duration_ms` |
| PostToolUseFailure | `tool_name`, `tool_input`, `tool_use_id`, `error` (string), `is_interrupt`, `duration_ms`. PostToolUse does NOT fire for a failed call. |
| PostToolBatch | `tool_calls: [{tool_name, tool_input, tool_use_id, tool_response(string)}]` |
| Stop | `stop_hook_active`, `last_assistant_message`, `background_tasks`, `session_crons` |
| Notification | `message`, `notification_type`. Observed `permission_prompt` ("Claude needs your permission", about 6 s after the prompt appeared) and `idle_prompt` ("Claude is waiting for your input", about 60 s after the turn ended). Docs list more types: `auth_success`, `elicitation_dialog`, `agent_needs_input`, `agent_completed`, etc. Optional `title`. |
| PermissionRequest | `tool_name`, `tool_input`, `permission_suggestions[]` (fired before the Notification) |
| SubagentStart | `agent_id` (for example `a90182435dd81f37b`), `agent_type` (for example `general-purpose`). No `permission_mode`. |
| SubagentStop | `agent_id`, `agent_type`, `agent_transcript_path` (`~/.claude/projects/<slug>/<session_id>/subagents/agent-<agent_id>.jsonl`), `last_assistant_message`, `stop_hook_active`, `background_tasks`, `session_crons` |
| Pre/PostModelSwitch | `from_model`, `to_model`, `requested_model`, `source` (`command`), `context_tokens`, `prompt_cache_warm`, `cache_ttl`, `estimated_cache_write_usd`, `pricing` |
| ConfigChange | `source` (`user_settings`), `file_path` |

Caveat: internal agents such as prompt suggestions fire **SubagentStop with `agent_type: ""` and no matching SubagentStart**. This was observed right after a normal Stop. Do not treat it as a real subagent. (high, also in the docs)

## 3. Subagents and file tools

- The subagent tool appears in hooks as **`tool_name: "Agent"`**, with `tool_input {description, prompt, subagent_type, run_in_background}`. The stream-json `init` tool list still names it `Task` (a legacy alias). A matcher of `Agent|Task` covers both. (high)
- A subagent's own tool calls **fire Pre/PostToolUse in the parent's hook config**. They carry the **parent `session_id`** plus `agent_id` and `agent_type`. Order observed: PreToolUse(Agent), SubagentStart, PreToolUse(Write, agent_id=...), PostToolUse(Write, agent_id=...), PostToolBatch, SubagentStop, PostToolUse(Agent, tool_response.agentId=...). (high)
- File-writing tools in 2.1.311: **`Write`, `Edit`, `NotebookEdit`**. `MultiEdit` is NOT in the built-in tool list (from the init event of `-p --output-format stream-json --verbose`). Also consider Bash (arbitrary writes) and MCP tools. (high for the list, medium on "only these write")

## 4. Process tree and environment

- `file` reports `Mach-O 64-bit executable arm64`. It is a **native binary**, not a node script. `ps -o args` shows the real argv, for example `claude --model haiku --setting-sources project --settings /...json`, and `claude -p <prompt> ...`. The process name is `claude`. (high)
- Hook ancestry (ps from inside the hook): `claude (CLAUDE_PID) -> /bin/sh /path/hook.sh`. When the command is a bare path, `sh -c` execs it, so no intermediate `sh -c` process is left. A command with pipes or `;` would keep `sh -c` in between. **The hook's PPID is the claude pid**, and `$CLAUDE_PID` gives the same value. (high)
- The hook **inherits claude's full environment**: `LAZARUS_PANE_UUID=test123` and `TMUX_PANE=%999` passed through. In the isolated tmux, `TMUX=/private/tmp/tmux-502/lazarus-verify,<pid>,0` and `TMUX_PANE=%0` were present. iTerm vars (`ITERM_SESSION_ID`, `TERM_SESSION_ID`, `TERM_PROGRAM`) were also present. NOTE: the full env includes secrets (for example `GITHUB_TOKEN`, `JIRA_API_TOKEN`, `CLAUDE_CODE_MESSAGING_TOKEN`), so never dump the whole env. (high)
- CLAUDE vars passed to hooks: `CLAUDE_PROJECT_DIR`, `CLAUDE_CODE_SESSION_ID` (matches `session_id`, and is updated after /clear), `CLAUDE_PID`, `CLAUDE_EFFORT`, `CLAUDECODE=1`, `CLAUDE_CODE_ENTRYPOINT` (`sdk-cli` under -p), `CLAUDE_CODE_EXECPATH`, `CLAUDE_CODE_SESSION_ATTENDED`, `AI_AGENT=claude-code_2-1-311_harness`. `CLAUDE_ENV_FILE` is set only for SessionStart, Setup, CwdChanged and FileChanged. There is **no `CLAUDE_SESSION_ID`**. Caveat: the tests ran nested inside another claude, so `CLAUDE_CODE_CHILD_SESSION=1` was inherited. The values above were the child's own. (high)

## 5. CLI flags (`claude --help` saved in `claude-help.txt`)

- `claude --resume <id> "prompt"` (interactive) **accepts an initial prompt**. Tested: it started, submitted the prompt (UserPromptSubmit fired) and answered. (high)
- `--resume <id>` **keeps the same session ID**, both interactive and `-p`. `--fork-session` creates a new ID (tested: a new uuid). `--session-id <uuid>` exists. `-p --resume <id> "prompt"` works headless. `-c/--continue` resumes the most recent session in the cwd. `-n/--name` and `--resume <name>` also exist. (high)
- Model and permission flags: `--model <alias|full>`, `--fallback-model`, `--effort low|medium|high|xhigh|max`, `--permission-mode acceptEdits|auto|bypassPermissions|manual|dontAsk|plan` (help says `manual`, while hooks and transcripts report `default`), `--dangerously-skip-permissions`, `--allow-dangerously-skip-permissions`, `--add-dir`, `--settings <file-or-json>`, `--setting-sources`, `--agent`, `--agents`, `--worktree`, `--bg`, `--bare`, `--safe-mode`. (high)
- **Trust dialog:** a never-trusted directory shows "Quick safety check..." on interactive start, and the DEFAULT choice is "No, exit". Resuming into an already-trusted cwd is fine. `-p` skips the dialog. (high)

## 6. Persistence of model and permission mode

- Transcripts live at `~/.claude/projects/<slug>/<session_id>.jsonl`. Subagent transcripts are under `<slug>/<session_id>/subagents/agent-<id>.jsonl`. Slug rule: every non-alphanumeric character becomes `-` (`/private/tmp/claude-502/lazarus-verify/work` -> `-private-tmp-claude-502-lazarus-verify-work`, `/Users/vaibhav.shukla` -> `-Users-vaibhav-shukla`). No `_` appears in any of the 312 existing slugs, and the longest is 150 characters. Truncation or hashing of very long paths was NOT verified. Prefer `transcript_path` from the hooks over computing the slug. (high / low for long paths)
- **Permission mode in the transcript:** every real `type:"user"` prompt record has `permissionMode` (it changed from `auto` to `default` after shift+tab). There are also standalone `{"type":"permission-mode","permissionMode":...}` records, but these lagged behind (they still said `auto` after the change), so use the last user record. Shift+tab fires **no hook**. The new mode first shows up on the next UserPromptSubmit or PreToolUse `permission_mode`. (high)
- **On resume, the permission mode is NOT restored.** The resumed session came back in the default mode (`auto` here), not the `default`/manual mode it had before. Lazarus must pass `--permission-mode` explicitly. (high)
- **Model in the transcript:** `type:"assistant"` records have `message.model` and `requestedModel`. `/model` is also recorded as a user record containing `<command-name>/model</command-name><command-args>sonnet</command-args>`. PreModelSwitch and PostModelSwitch fire with from/to. On resume, the **model IS restored from the session**: a haiku session resumed with `-p` and no `--model` ran on haiku, while a fresh run used sonnet. The docs say PostModelSwitch has `source: "resume"` for this. Passing `--model` explicitly is still the safe choice. (medium-high)
- **WARNING:** in 2.1.311, `/model X` **writes `"model": X` to `~/.claude/settings.json`** ("saved as your default for new sessions"). This happens even when the session was started with `--setting-sources project`, and it fires ConfigChange in every live session.

## 7. /clear and resume

- `/clear` sends `SessionEnd{reason:"clear", session_id:OLD}` and then `SessionStart{source:"clear", session_id:NEW, transcript_path:NEW}`. It is the **same claude process** (same CLAUDE_PID), and `CLAUDE_CODE_SESSION_ID` is updated. Lazarus must re-map the pane to the new ID. (high)
- `claude --resume <id>` sends `SessionStart{source:"resume", session_id: same id}`. (high)
- `/exit` sends `SessionEnd{reason:"prompt_input_exit"}`. The end of a `-p` run sends `reason:"other"`. A power loss sends NO SessionEnd, which is the case Lazarus exists for.

## Side effects of this verification (for the user's awareness)
- `/model sonnet` in the test session overwrote `model` in `~/.claude/settings.json` (`opus[1m]` -> `sonnet`) at about 19:55 IST. It was restored to `"opus[1m]"` within about 1 minute by a single string replacement. All other keys were unchanged. Live sessions received ConfigChange events.
- Accepting the trust dialog added a trust entry for `/private/tmp/claude-502/lazarus-verify/work` to `~/.claude.json`. Test transcripts are in `~/.claude/projects/-private-tmp-claude-502-lazarus-verify-work/`. Session-env dirs are in `~/.claude/session-env/`.
