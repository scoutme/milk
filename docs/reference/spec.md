# milk — specification

## Overview

milk is a terminal agent host: it routes each prompt between a primary inference agent and a configurable escalation agent mid-workflow, maintaining full session context across the switch, and layers tools, MCP, multi-agent orchestration, memory, and evaluation on top. Six surfaces make up the product — **routing & sessions**, **providers**, **tools & MCP**, **orchestration** (background agents + the native `/workflow` engine), **memory & safety**, and **observability/eval**. Any backend can serve either role — see [docs/guides/providers.md](../guides/providers.md) for the full catalog and the one routing constraint milk expects you to honor (escalation should be smarter/pricier than primary).

The primary use case is code assistance and shell automation for a single user.

This page is the architecture/CLI reference. For task-oriented docs, start at [docs/start/getting-started.md](../start/getting-started.md); see also [docs/guides/workflows.md](../guides/workflows.md), [docs/guides/tooling.md](../guides/tooling.md), [docs/guides/operations.md](../guides/operations.md), and [docs/reference/eval.md](eval.md).

---

## Architecture

### Components

```
milk [prompt | flags]
       │
       ▼
┌─────────────────────────────────────────────────────┐
│  Session State Machine                              │
│  ROUTING → LOCAL | ESCALATION | ESCALATION_WAITING  │
└──────────┬──────────────────────────────────────────┘
           │
           ▼
┌──────────────────────────┐
│  Router                  │
│  1. Explicit flags       │  --escalate, --primary
│  2. Session state check  │  ESCALATION_WAITING → bypass
│  3. Rules layer          │  heuristics + weighted scorer
│  4. Primary model        │  primary model self-classification
│  5. Default: try local   │
└────────┬─────────────────┘
         │
    ┌────┴──────────┐
    ▼               ▼
PRIMARY              ESCALATION
agent                agent
(any AgentConfig)    (any AgentConfig)
local / bedrock /    local / bedrock /
claude-cli / …       claude-cli / …
```

Routing mechanics, session states, and the native `/workflow` engine are covered in [docs/guides/workflows.md](../guides/workflows.md).

---

## Project layout (abridged)

```
cmd/milk/
  main.go           Cobra root command (single-prompt mode); builds TurnRunner instances
  repl.go           bubbletea TUI — transcript viewport, textarea, status bar, /agent switch
  runner.go         TurnRunner interface + three implementations (localRunner, cliRunner, subprocessRunner)
  dispatch.go       runPrimary / runEscalation — role-specific session bookkeeping shared by single-shot and TUI
  interactive.go    slash commands, help text (canonical command signatures), prompt label helpers
  completion.go     tab completion: command/subcommand cycling, @-paths, value-mode insertion
  namespaces.go     parameter name-space index + multi-value list positions for slash-command completion (agents, MCP, panels, …)
  ansi.go           ANSI colour helpers and activity spinner
  notify.go         notification toasts: queue/history, expiry tick, overlay render, /notifications (ADR-0048)
  panel_memory.go   right-side memory panel (/panel memory)
  panel_workflow.go workflow progress panel (/panel workflow)
  panel_project.go  files panel (/panel files; "project" is a legacy alias)
  panel_git.go      git graph panel (/panel git)
  panel_roots.go    multi-root workspace roots shared by both panels (/root, issue #501)
  panel_events.go   panel content events: per-event toasts + edge-based auto-open/veto release (#347, ADR-0095)
  changeset.go      session changeset (trace + `git status --porcelain -b`) and the always-on status probe
  gitgraph.go       git data fetch + code-laid commit-graph lanes
  workflow_cmd.go   /workflow slash command + interactive wizard
  workflow_runner.go workflowTurnRunner adapter (wraps TurnRunner with per-role session tracking)

internal/
  workflow/         workflow engine: Workflow interface, TurnRunner adapter interface, State/verdict/turn
                    definitions (dev.yaml, pair.yaml, swarm.yaml, team.yaml); interpreter (interp/)
  config/           config loading and defaults (~/.milk/config.json)
  session/          session state machine + JSON store (~/.milk/sessions/; format additive-only across versions)
  router/           routing: rules layer → weighted scorer → primary-model classifier
  agent/local/      OpenAI-compat HTTP client; Bedrock Converse native path; SigV4/Bearer/token_cmd
                    auth transports; tool loop; streaming tool-format FSM detector
  agent/claude/     claude CLI subprocess driver; stream-json parser; permission-prompt protocol
  agent/subprocess/ generic subprocess agent: NDJSON stream protocol, tag interception
                    (<milk:need:>, <milk:percept:>, <milk:escalate:>)
  agent/aider/      aider-cli provider (wraps subprocess agent)
  agent/smolagent/  subprocess provider (wraps subprocess agent)
  escalation/       context builders: static instruction block + dynamic summary sent to escalation agent
  instructions/     loads the target repo's AGENTS.md (falling back to CLAUDE.md for the local-model
                    path only) into agent system/static context, cached by file mtime
  textbudget/       shared head+tail truncation helper for bounding large text before prompt hand-off
  memory/           Percept store; NREM decay/prune/promote consolidation (~/.milk/memory/)
  obs/              OpenTelemetry file exporters (~/.milk/otel/)
  claudesettings/   ~/.claude/settings.json reader (allowed tools, directories, AWS refresh command)
  oversight/        remote oversight interface (Telegram notifier)
  transport/acp/    ACP v2 wire protocol (JSON-RPC types, session/update kinds); streamjson/ — NDJSON event streams
  contextreduce/    context-reduction ladder: tool/percept pruning when the prompt crowds the context window
  plugin/           plugin system: marketplaces, installs, plugin agents/commands/skills/MCP shims
  theme/            theme data: builtin themes, palette/ANSI derivation
  tasks/            task store backing /tasks and /task done
  events/           host-agnostic Host interface (notifications, permission prompts, structured input)
  loop/             loop detection: doom-loop gate + n-gram repetition monitor
  updater/          self-update: release checks, download + binary replacement
  tags/             milk tag constants (<milk:need:>, <milk:percept:>, <milk:escalate:>)
```

### Agent dispatch layers

```
TurnRunner.Execute()       provider-specific inference (one of three implementations)
       │
runPrimary / runEscalation role-specific session bookkeeping (dispatch.go)
       │
run() / runTurn()          single-shot or TUI entry point; builds runners, drives router
```

Any agent can be exposed as a callable tool to any other agent (Agent-as-Tool) — see [docs/guides/tooling.md](../guides/tooling.md#agent-as-tool).

---

## Backend-specific escalation notes

### Claude CLI escalation mechanics

Implementation detail for the `claude-cli` provider specifically — see [docs/guides/providers.md — Claude Code CLI](../guides/providers.md#claude-code-cli) for configuration, and [docs/guides/workflows.md — Context handoff](../guides/workflows.md#context-handoff) for the cross-provider handoff format.

- **AWS credential injection**: when `aws_auth_refresh: true`, milk reads the `awsAuthRefresh` command from `~/.claude/settings.json`, runs it before each turn for fresh STS credentials, and injects them as explicit `AWS_*` env vars into the subprocess. Conflicting inherited vars (`AWS_BEARER_TOKEN_BEDROCK`, `ANTHROPIC_DEFAULT_*_MODEL`, `AWS_PROFILE`, etc.) are stripped to prevent wrong-account overrides. See ADR 23.
- **First escalation turn**:
  ```
  claude --print --output-format stream-json \
         --session-id <new-uuid> \
         --append-system-prompt-file <static-ctx> \
         --append-system-prompt-file <dynamic-ctx> \
         -- "<user prompt>"
  ```
- **Subsequent turns** (`--resume`):
  ```
  claude --print --output-format stream-json \
         --resume <escalation-session-id> \
         --append-system-prompt-file <full-static-ctx> \
         -- "<milk-context>…</milk-context>

  <user prompt>"
  ```
  Claude Code replays the system prompt recorded on the session's first request (`--system-prompt-snapshot`, default on), so a system-prompt file on resume only takes effect if that turn compacts — milk passes the full static block for exactly that case. Context that is new for the turn (dynamic summary, re-injected instructions) travels in a `<milk-context>` block prepended to the prompt, omitted when there is nothing new or it is identical to the previous resumed turn's block (`claude.WithTurnContext`, `cliRunner.Execute`).
- `session_id` is extracted from the first NDJSON message and persisted to the milk session file.

#### Permission prompt flow

milk passes `--permission-prompt-tool stdio` on every invocation. When Claude wants to use a tool that isn't pre-approved, it emits a `control_request` NDJSON event and pauses; milk intercepts it and, in TUI mode, routes a blocking prompt through the bubbletea message queue (ADR-0015):

1. The agent goroutine calls `tuiInputReader.readLine(prompt)` and blocks on a channel.
2. The TUI appends the prompt to the transcript and switches key events to `handlePermKey`.
3. The user types `y`/`n` and Enter; Ctrl-C sends `n`.
4. milk writes a `control_response` JSON to Claude's stdin; the agent goroutine unblocks.

The prompt shows the tool name, key arguments, and — for `workingDir` blocks — the restricted path. The session stays alive throughout; no `--resume` round-trip needed.

`dangerously_skip_permissions` bypasses this flow entirely (auto-approve all); `/skip-permissions on|off` overrides it per session without restarting. `allowed_tools`/`add_dirs` pre-approve specific tools/directories without ever prompting.

##### Pre-flight "Stream closed" failures

A second failure class sits *before* the permission-prompt handler: Claude Code's directory-trust pre-flight check. When it fires, the tool returns `"Stream closed"` — no `control_request` event, no prompt, the turn ends silently with partial output. milk handles this in two layers:

1. **Baseline pre-approval**: `Bash`, `Read`, `Write`, `Edit` are always merged into `--allowedTools` on every invocation; `/tmp` is always added to the trusted directory list alongside `cwd`. Eliminates the failure for most fresh-workspace first turns.
2. **Post-turn detection and retry**: milk's stream parser tracks `type:"user"` NDJSON messages; a `tool_result` block whose content is `"Stream closed"` is correlated back to the tool name via a per-turn registry and recorded. After the turn, milk presents each failed tool, offers a tool/directory grant, persists it to `~/.claude/settings.json`, and retries via `--resume`. See ADR-0035.

---

## CLI Interface

### Usage

```
milk                          # interactive REPL mode
milk [flags] <prompt>         # single-prompt mode
milk [flags] <prompt> --output-format json|stream-json  # machine-readable single-prompt mode
milk serve --acp              # long-lived ACP v2 agent server (editor embedding)
milk tuitester <file> [--refresh N]   # render a transcript dump in a test TUI; --refresh 0 = reload on file change, N > 0 = every N seconds (see docs/reference/tuitester.md)
milk state export <dest.tar.gz> [--include-config]   # pack memory + sessions into a portable bundle
milk state import <bundle.tar.gz> [--dry-run] [--force] [--remap-cwd old=new] [--import-config]  # merge a bundle into this machine
milk update check             # check GitHub for a newer milk release
milk update install           # download and install it (replaces the milk binary)
milk version                  # print the build version
milk server start|stop|status # manage the local inference server (per agent)
milk config docs|mcp|agent    # config how-tos; headless MCP/agent config management
```

`--output-format` and `milk serve --acp` are machine-readable output
surfaces — see [docs/guides/tooling.md — Machine-readable output](../guides/tooling.md#machine-readable-output)
and, for ACP integration specifically, [docs/reference/acp-integration.md](acp-integration.md).

### Interactive mode

`milk` with no prompt argument starts a REPL built on charmbracelet/bubbletea. The input prompt uses `❯` as the prefix. The status bar reflects the current routing state and active agent. The header line shows the logo, the tagline, the **running version** (`github.com/scoutme/milk vX.Y.Z  sess:…  ctrl+o palette  /help` — bold against the dim identity group, yellow `dev` for builds without version metadata), the session token/cache totals, and the discoverability pair `ctrl+o palette  /help` (the command-palette key sits beside `/help` in every width variant; under the supermilk skin both hints carry the accent — [ADR-0077](../adr/0077-tui-skins.md)); on narrow terminals the right group degrades to `v…  sess:…  ctrl+o palette  /help`, keeping the version and both hints visible (the CLI equivalent is `milk --version`, ACP clients get it from `initialize`'s `implementation.version`).

**The terminal's own tab/window title carries the same state** (`window_title.go`, [ADR-0076](../adr/0076-bubbletea-v2-ui-modernization.md)): `milk <glyph> <agent> · <state>` — the glyph *replaces the separator after the app name*, sitting right before the agent like the status bar's spinner, so a long agent name can hide the state word in a truncated tab title but never the glyph (`● … idle`, `⠋ … working`, `? … needs input` for permission/elicitation asks). The working glyph rotates with the status-bar spinner on the 80ms busy tick; the OSC title is rewritten only when the string changes (issue #367). While the terminal window is unfocused the input area renders dimmed with no blinking cursor and restores instantly on focus (`tea.BlurMsg`/`FocusMsg`), so a backgrounded tab stays quiet.

**Slash commands:** `/escalate`, `/primary`, `/alternates`, `/sessions`, `/new`, `/clear`, `/resume`, `/drop`, `/paste`, `/skip-permissions`, `/agent`, `/colorize`, `/theme`, `/think`, `/tools`, `/workflow`, `/config`, `/init`, `/open`, `/update`, `/restart`, `/interrupt`, `/notifications`, `/help`, `/exit`, plus `/permissions`, `/mcp`, `/tips`, `/bg`, `/attach`, `/otel`, `/metrics`, `/usage`, `/tasks`, `/task done <id>`, `/history`, `/reload`, `/queue`, `/root`, `/setup`, `/server`, `/bash`, `/keys`, `/plugins`, and the memory/panel commands below — `/learn`, `/memory`, `/forget`, `/export`, `/dump`, `/panel` (`/help` in-app always lists the full current set; `/quit` is an alias of `/exit`, and `/list` is a deprecated hidden alias of `/sessions`, kept one release)

**Memory commands:** `/learn <statement>`, `/memory [global|session|<pattern>]`, `/memory show <pattern or #id>`, `/memory stale` (which global percepts are due for archiving), `/memory archive` (list archived percepts), `/memory restore <id>` (bring an archived percept back), `/forget <pattern or #id>`, `/export [--no-reasoning] [session <id|prefix>] [json|<path>]` — reasoning (`<reasoning>…</reasoning>` fences / JSON `thinking` fields) is included by default and stripped by the flag (deterministic either way — fold state never enters an export); see [docs/guides/operations.md — Memory](../guides/operations.md#memory). `/dump [<path>]` writes the transcript (replayable input + as-painted render) to a file for `milk tuitester` — see [docs/reference/tuitester.md](tuitester.md).

**Panel commands:** `/panel memory`, `/panel tasks`, `/panel background`, `/panel workflow`, `/panel files`, `/panel git` (also F1-F6) — see [docs/guides/operations.md — Keyboard shortcuts](../guides/operations.md#keyboard-shortcuts) and [docs/guides/workflows.md](../guides/workflows.md#the-native-workflow-engine). Panel open/closed choices are durable preferences by default (`remember_panel_state`, ADR-0078): saved to the folder's `~/.milk/panel-state/<name>-<hash>.json` on every manual toggle, restored at startup, and never overturned by content-driven auto-open. The memory panel is closed by default and opens when the percept store has content.

#### Tab completion and multi-value parameters

Parameter value completion is name-space aware: agent names, MCP servers, panels, workflows and tool-agents each complete at their declared positions (the `multiValueParams`/name-space tables in `cmd/milk/namespaces.go` are the single source of truth shared by completion, validation and help), with the name space shown beside the hints. On list-taking parameters a comma starts a fresh completion segment — `/mcp assign gh,sl<TAB>` completes the second server while keeping the first.

Multi-value positions — `/mcp assign|unassign` on both sides of `for`, and the `for <agent>|global` scope of `/agent tool enable|disable|add|remove` — accept comma-separated lists and apply every combination (several servers × several agents for `/mcp assign`). Validation is all-or-nothing: one invalid name rejects the whole call with a per-item report and applies nothing (no silent partial application). `global` is a scope, not an agent name, and cannot appear in a list.

**/skip-permissions** toggles `dangerously_skip_permissions` for the current session: `on` makes the escalation agent auto-approve all tool uses; `off` (default) re-enables per-tool prompting. Alone, shows current state. A red warning banner appears at startup if already on via config. A real toggle also clears the session permission mode (below) so the two "stop asking" states cannot stack.

**/permissions** manages the permission-ask policy. The bare form lists the session mode, the timed-answer policy (background asks and doom-loop confirmations) and any pending asks. `mode allow-all|deny-all|off` sets the **session permission mode** (issue #302): when set, every tool ask is answered without prompting — approved (`allow-all`) or denied with the usual `tool X was denied by user` error (`deny-all`) — and no grant is ever written to the persistent store. The mode is also settable from the prompt itself: typing `a` or `d` at a permission prompt answers the pending ask(s) and adopts the mode for the rest of the session (`Allow? [Y/n/a/d]`); over ACP the same choices are the `Always allow` / `Always deny` dialog options; the TUI status bar shows `[perms: allow-all|deny-all]` while active. The doom-loop safety gate is deliberately exempt — it keeps prompting no matter the mode. `default allow|deny [safety]` and `timeout <secs> [safety]` override the timed answers for the session (see docs/guides/operations.md).

**/agent** manages agent backends at runtime:

| Subcommand | Action |
|---|---|
| `/agent` | Show active primary and escalation backends |
| `/agent list` | List all configured backends; active marked with `*` |
| `/agent switch <name> as primary\|escalation` | Switch role to the named backend (prompts if args missing) |
| `/agent add` | Add a backend via interactive wizard |
| `/agent add name=… url=… model=… [provider=…] [api_key=…] [aws_region=…]` | Add inline |
| `/agent remove <name>` | Remove a backend from config (must not be active) |
| `/agent tool list [<agent>\|global]` | List tool-agents (effective merged for primary by default) |
| `/agent tool enable\|disable <tool> [for <agent>\|global]` | Enable/disable a tool-agent entry (prompts for missing args) |
| `/agent tool add <tool> description=<desc> [for <agent>\|global]` | Add a new tool-agent entry (prompts for missing args) |
| `/agent tool remove <tool> [for <agent>\|global]` | Remove a tool-agent entry (prompts for missing args) |

`/agent tool` arguments are parsed quote-aware: a value wrapped in `"` or `'` keeps embedded spaces and the reserved word `for` — `/agent tool add mimo-pro-local description="coding agent for specific coding task" for gemma` stores the description verbatim and scopes the entry to `gemma`. The scope separator is the last standalone `for` token, so an unquoted description may itself contain `for` as long as the scope follows it. Missing required arguments (the tool-agent name, and `description=` for `add`) open a step-by-step wizard — name → description → scope, with Enter at the scope step meaning the default (the active primary agent) — instead of a bare usage line, mirroring `/agent add` and `/agent switch`.

New backends are appended to `agents` in `~/.milk/config.json` immediately; `/agent switch` assigns a role in the current session.

**/colorize** controls transcript syntax and Markdown rendering:

| Subcommand | Action |
|---|---|
| `/colorize` | Show current mode |
| `/colorize off` | Disable all colorization |
| `/colorize fenced` | Highlight fenced code blocks only |
| `/colorize balanced` | Fenced blocks + inline Markdown (default) |
| `/colorize full` | Full glamour Markdown render — experimental |

Persisted to config immediately, effective on next render.

**/theme** manages TUI themes — configuration over a common basis, never code ([ADR-0107](../adr/0107-themes-as-data.md)):

| Subcommand | Action |
|---|---|
| `/theme` | Carousel: `←/→`/`↑↓`/wheel browse themes with the whole TUI live-previewing the candidate (terminal palette included), `enter` applies + persists, any other key closes and restores the original |
| `/theme carousel` | The same browse flyover as bare `/theme` |
| `/theme <name>` | Switch to a theme (builtin or drop-in) |
| `/theme list` | Every theme with its source (builtin/user/project), look and tagline, plus load warnings for invalid theme files |
| `/theme view [name]` | Print a theme's JSON to the transcript — builtins included, the copy-paste starting point for authors (defaults to the active theme) |
| `/theme new` | Theme-builder wizard with live preview: from an existing theme / from scratch / darken-lighten variant (arrows step lightness, shift+arrows saturation); review shows the exact JSON; saves to `~/.milk/themes/<name>.json` |
| `/theme reload` | Rescan the theme dirs — drop a JSON file in, no restart |

**A theme file** is a JSON document (the working examples are `internal/theme/themes/off.json`, `space.json` and `supermilk.json`, printable via `/theme view`):

| Field | Meaning |
|---|---|
| `name` | Lowercase slug; the file's identity |
| `extends` | Inherit from another theme (chain, cycle-checked); later fields override earlier ones |
| `derived_from` | Provenance metadata written by the builder |
| `look` | `classic` \| `skin` — the bounded shape choice; plus `tool_rows` (`plain`\|`accent`) and `scrollbar` (`classic`\|`slim`) |
| `tagline` | Line under the wordmark |
| `colors` | The 11-token palette: `base` (the ground), `raised`, `toast`, `hairline`, `thumb`, `text`, `muted`, `accent`, `accent_lo`, `think`, `focus` |
| `chrome` | The surfaces one palette slot cannot serve: `header_bg`, `panel_title`, `panel_section`, `border`, `panel_alt`, `think_surface`, `perm_fg`/`perm_bg`, `wordmark`, `agent_sage`/`agent_steel`, `stale_*`, `change_*`, `selection`, `completion`, and the ≤16-entry `pulse` ramp |
| `terminal` | The emulator palette pushed while active (OSC 10/11/12 + `ansi16`); omit to leave the terminal alone |

A colour is `"#rrggbb"` (any ground) or `{"dark":"#rrggbb","light":"#rrggbb"}` (picked by the detected terminal background). Tokens left empty derive from the common basis (`raised`←lighten(`base`), `toast`←mix, `accent_lo`←mix, `focus`←mix, …), so a hand-written theme can be six colours; absent tokens stay absent. **Declared colours are rendered**: `text` inks the prose and tool-fold bodies (and feeds the terminal ink), `base` grounds the view and is pushed as the terminal background, `chrome` resolves per surface with the classic constants as fallbacks — a darken/lighten variant (`Transform`) moves palette, chrome and terminal ramp together.

**Discovery** (later shadows earlier): builtins (`off`, `space`, `supermilk` — embedded JSON descriptors, the same schema) → `~/.milk/themes/*.json` → `<project>/.milk/themes/*.json`. Invalid files are skipped with a warning (`/theme list` shows it). The choice is persisted as `theme` in `config.json` and applied live; a theme that declares a terminal palette pushes it while active (ground/ink/cursor fall back to the palette) and hands it back on switch or exit. Every switch re-anchors the terminal before painting: its own palette is restored, the background re-asked at that native ground, and the theme's ground painted only when the answer arrives (or at a 500 ms fallback for terminals that never answer OSC 11) — a paint issued *before* the question would answer it with milk's own colour and latch that variant forever (the paint protocol, [ADR-0107](../adr/0107-themes-as-data.md)), so the dark/light variant always matches the ground the terminal actually uses. See [ADR-0107](../adr/0107-themes-as-data.md) and, for the pre-data skins history, [ADR-0077](../adr/0077-tui-skins.md).

**/think** manages reasoning/thinking blocks (issue #208, [ADR-0067](../adr/0067-thinking-first-class-view.md)): `/think` (status: block count and fold state), `/think expand` / `/think collapse` (pin every block open/closed), `/think view` (swap the main area to a thinking-only stream; Esc returns). Every reasoning run renders as a fold container whose header is information-only — `▸ thinking · N lines` folded, `▾ thinking · N lines` expanded (`· streaming` on a block opened while it is still arriving) — folded by default at all times, streaming or complete, with no auto-open: while reasoning streams in the header's line count updates live. Fold containers render on their own background (the thinking surface), visually distinct from the standard transcript at every fold state — full-row: every container row (header, body, blank and wrapped continuation rows) paints the background across the whole row width, not just behind the glyphs. Click a header to expand/collapse just that block; **Ctrl+T** toggles the most recent block (the streaming one, if any) — either action pins the block, so one opened mid-stream stays open when streaming ends. A new block keeps the folding status the previous one was left in (folded by default, open while the user is watching); a new turn collapses the previous turns' blocks while that status is folded — `/think expand` defines the current default and opts out of the tidy entirely, which never changes the status itself. There is no hidden mode: headers always render. `/think on|off` were removed with the fold model (a `/think on|off` typed in the TUI answers with a pointer to the fold commands). Applies to both primary-model `<think>` blocks and Claude extended thinking; loop detection consumes reasoning regardless of fold state. Over ACP, `/think on|off` keeps its data-plane meaning — relay or withhold `agent_thought_chunk` thought updates — the same state as the `think` session config option, seeded from `show_reasoning`; TUI fold state is independent of it. The *starting* fold status is itself configurable via `think_fold_default` (default `folded`; `"expanded"` seeds sessions so blocks arrive open and the tidy is opted out from the start — per-session actions still win). Pressing **Ctrl+T** twice within 400ms folds every fold container on screen — thinking and tool blocks alike (one gesture, `/think collapse` + `/tools collapse`).

**/tools** manages the tool-call fold containers ([ADR-0102](../adr/0102-tool-call-fold-containers.md)): `/tools` (status: block count and fold state), `/tools expand` / `/tools collapse` (pin every block open/closed — defining the turn-tidy status, the same rule as `/think expand`), `/tools view` (swap the main area to a tool-only stream of full inputs and outputs; Esc returns). Every main-turn tool call renders as a fold container — header `▸ <tool> · <summary> — N lines` (one row, truncated to fit), `· running` until the outcome lands, `· error` on failure — folded by default, click a header to toggle (the Ctrl+T double-press folds these with the thinking blocks). Expanded shows the pretty-printed input and the result as the model consumed it (capped identically). The container replaces the streamed `»` hint line on the main turn's stream; background jobs, workflow live views and agent-as-tool runs keep their hints (the workflow view receives the identical line), and the inline file-edit diff renders right after the container. One row + surface signature keep the two fold families' click ordinals disjoint ([ADR-0067](../adr/0067-thinking-first-class-view.md) reasoning blocks are unaffected); a `/resume` switch clears the blocks with the transcript, and restart does not replay them from the persisted trail (resume parity with reasoning). Busy-safe, TUI-only.

**Session goal (need)**: the current session goal is set by the model — either agent tags its output stream with `<milk:need:NONCE>…</milk:need:NONCE>` (intercepted like `<milk:percept:>`), and the latest tag becomes the session's need. Shown in the memory panel and injected into escalation context; an agent's custom `prompt`/`prompt_file` can place it via the `{{milk:need}}` placeholder. The goal is restart-safe: a load within `NeedRestartGrace` (10 min) of the session's last activity (every turn and every need write stamps it) is a **resume** and never touches need state — only a genuinely paused session lets the load-time housekeeping run (a need predating the session's last escalation turn is treated as fulfilled and cleared, or the goal ages past 24h).

**/workflow** runs a named multi-agent pipeline in the background (`/workflow status` and `/workflow cancel` manage it) — see [docs/guides/workflows.md — The native `/workflow` engine](../guides/workflows.md#the-native-workflow-engine).

**/config** manages configuration:

| Subcommand | Action |
|---|---|
| `/config` | Print current config JSON in the transcript |
| `/config show` | The same, annotated per field `[global]`/`[local]`/`[default]` (merging a local `.milk/config.json` when present) |
| `/config init` | Run the interactive setup wizard (alias: `/init`). **Additive**: the answers merge into the existing config — the primary agent is configured, everything else (MCP servers, routing rules, permissions, extra agents, …) is kept. Like the CLI it asks where to save — project-local `.milk/config.json` or global; `local`/`global` preselects the answer and skips the question |
| `/config init rebuild [local\|global]` | The wizard with the destructive commit: the config is rebuilt from the answers alone (alias: `reinit`) — everything the wizard doesn't ask about is reset, and the summary says what was |
| `/config init empty [local\|global]` | Skip the wizard: create just the minimal empty config file (`{}`) — the no-questions bootstrap for a project-local override (default scope: local) |
| `/config open` | Open `~/.milk/config.json` in the configured editor |

Same commands on the CLI as `milk config`, `milk config init` (`--rebuild` for the destructive commit, `--empty` for the no-wizard bootstrap; `--local`/`--global` pick the save scope instead of the prompt), `milk config show`, `milk config open`. Editor selection uses `config_editors` (see below). The wizard also adopts what other harnesses already have: Claude Code/Desktop MCP servers (offered in an import step — see [docs/guides/tooling.md — MCP servers](../guides/tooling.md#mcp-servers)) and provider keys from Claude's `settings.json` `env` maps.

The CLI's `--local`/`--global` config-save flags are spelled as `--local`/`--global` tokens on the TUI's config-writing commands (`/agent add|remove|switch|tool …`, `/mcp add|remove|assign|unassign …`); without them a save goes to the project-local config when one exists, else global.

**`milk otel`** manages observability settings — see [docs/guides/operations.md — Observability](../guides/operations.md#observability).

**/open** opens any file in the configured editor: `/open <path>` (or `/open @<path>`, `@` stripped automatically). The agent can also open files via the `open_file` tool.

**/update** manages self-updates: it checks GitHub for newer milk releases, compares versions, and downloads and installs the appropriate binary for the current platform.

| Subcommand | Action |
|---|---|
| `/update` / `/update check` | Check GitHub now (15s timeout); explicit checks bypass the 24h throttle. In the TUI, a release already found is reported without a new request |
| `/update status` | Show the update state and the available release |
| `/update install` | Download and apply the newest release (status-bar progress in the TUI). The binary is replaced in place; the running milk process must be restarted to use it — `/restart` does exactly that. On package-manager installs (a `<binary>.channel` stamp of `pypi`/`npm`, issue #508) it refuses and routes to the manager's own update instead — see docs/guides/operations.md — Self-update |
| `/update install force` (also `/update force`) | Override the install-channel refusal and replace the binary in place anyway, after a warning that the package manager may revert it on its next install (CLI: `milk update install --force`) | On Windows the running `milk.exe` is renamed aside and the verified download takes its place (applied on restart); if the rename is refused the download is staged as `milk.exe.new` and swapped in automatically at the next start (`staged — … applied on next start`), with a printed temp-path manual fallback only when staging is denied too (see docs/guides/operations.md — Self-update) |
| `/update skip` | Suppress the pending release: its tag is written to `update_skipped_version` and filtered from every later check (including the startup check) until a newer release appears |

Startup/background release checks are throttled by `update_last_check` (at most once per 24h, shared between the TUI and ACP) and gated by `update_check`/`update_channel` (see Configuration). When a newer release is found at startup, the TUI shows a status-bar badge (`⬆ <tag> available — /update install`); `milk serve --acp` sends an equivalent one-shot notice per session (see [docs/reference/acp-integration.md](acp-integration.md)).

The CLI equivalent is `milk update check` and `milk update install` (non-interactive; `install` ignores `/update skip` and always takes the latest release).

**/restart** (TUI only, issue #258) quits and relaunches milk with the very same starting command, resuming the current session:

- **Binary launch** — re-execs the (possibly just `/update install`-replaced) binary with the original argv; session-shaping flags (`--new`, `--continue`, `--session`) are replaced by `--session <current-id>` so the conversation resumes even when milk was launched with `--new`. Every other flag is replayed verbatim.
- **`task run` launch** — re-runs the same task (`task run`) in the launch directory, so the binary is rebuilt from the changed codebase instead of re-running a stale one. Detected from the parent process at startup; the session then resumes via the default resume-most-recent behavior.
- **Busy refusal** — refused while a turn, PTY shell pane, workflow, background agent or background shell is running (finish or cancel it first, e.g. Ctrl+C or `/bg stop`).
- **Safety** — the relaunch argv comes only from the process's own startup capture (argv, binary path, parent process), never from config or a model-provided string. The terminal is restored (alt-screen left) before the exec.
- **Windows handover** — Windows has no exec, so the old process stays alive as a silent waiter: the shell stays blocked on it, it stays blocked on the relaunched instance. The shell therefore can't print its prompt or read console input while the new instance takes over — the relaunched milk owns the terminal from its first frame, keystrokes can't be split between the two, and quitting it returns exactly one clean prompt (previously the two processes raced the shared console and garbled the screen). The waiter absorbs console Ctrl+C/Ctrl+Break events (both surface as `os.Interrupt` on Windows; `signal.Ignore` would not protect it), and process-global subsystems — the oversight poller, background jobs — are cancelled before the handover so only one instance owns them. Cost: one idle process per past `/restart` in the same window. Live-verified on Windows (see issue #313).

Not available over ACP (the client cannot survive its server process being replaced) or in one-shot CLI mode. A `go run ./cmd/milk` launch is not restartable (the temporary binary is gone after exit) — use `task run` or an installed binary.

**/interrupt** (issue #288) cancels the running turn — the Ctrl+C equivalent (`handleBusyKey`'s action: `cancelTurn` + the `[interrupted]` completion note) — on every surface:

- **TUI** — typed like any command (also via busy-Enter; `busySafeCommands` keeps it executable while a turn runs, where other commands answer "unavailable while agent is responding"). With no turn running: `nothing to interrupt`.
- **Remote input (Telegram)** — routed around the busy queue: it acts on the very turn that would otherwise swallow the message; an idle interrupt never reaches the model as prompt text.
- **Recognition** — the shared first-token rule, exactly like every other slash command: the message/prompt must *start* with `/interrupt` (exact, or with trailing words like `/interrupt stop it` — rest ignored); an occurrence **mid-input** (`please /interrupt now`) or a lookalike (`/interrupted`) is ordinary text on every surface — it queues (busy) or reaches the model (idle), it never cancels.
- **ACP** — an input whose **first token** is `/interrupt` is intercepted before `turnMu` (it must not queue behind the turn it targets), echoes to the client, cancels and answers immediately; mid-input stays plain prompt text, and idle it runs through `acp_commands.go` like every other command. Native `session/cancel` is unchanged.
- Interrupted turns notify remote oversight as `⏹ *agent* turn interrupted` (a cancellation is not an error).

**Commands usable while a turn is running**: beyond `/interrupt`, the permission family — `/permissions` (listing and `mode|default|timeout` overrides) and `/skip-permissions` — runs at once instead of waiting for the turn: they act on session-level settings guarded by a mutex / atomics (the running turn's background asks and permission checks read the same state), dispatch nothing, and are what a user needs while a turn is waiting on, or about to raise, an ask. TUI: in `busySafeCommands`; ACP: `acpBusySafe` is intercepted before `turnMu` like `/interrupt` (echo + result, the running turn untouched); a test pins ACP's list as a subset of the TUI's.

**Multi-line input**: Shift+Enter/Alt+Enter inserts a newline; Enter submits. Bracketed paste is handled transparently.

**Clipboard binary paste**: when a bracketed paste yields empty text, milk probes the system clipboard (`xclip`/`wl-paste`) for non-text content (e.g. `image/png`); found content is saved to a temp file and staged as a pending attachment, same as `/attach`. No special key combination beyond a normal paste gesture.

**Pasted content never triggers commands**: a slash command, `!`-prefixed shell command, or direct-bash shortcut only fires when its leading token was typed, not pasted — pasting a transcript that happens to start with `/learn` or `!rm -rf` is sent to the agent as inert prompt text instead of executing. Typing a command and then pasting its argument (e.g. `/escalate ` followed by a pasted paragraph) is unaffected, since the paste doesn't occupy the leading position.

**Keyboard**: Up/Down navigates input history (single-line mode); Ctrl-C clears a pending force-mode flag or exits; Ctrl-D exits.

### Flags

| Flag | Description |
|---|---|
| `--config-root <dir>` | Global (applies to every command): use `<dir>` as milk's state root — `config.json`, sessions, memory, jobs, history, otel, `mcp_oauth` — instead of `~/.milk`, and export it to child processes. `$MILK_CONFIG_ROOT` is the env equivalent. Use for a clean sandboxed setup (tests, demos) without touching the real config |
| `--escalate` | Force route to escalation agent for this turn |
| `--primary` | Force route to primary agent for this turn; breaks ESCALATION_WAITING state |
| `--new` | Start a new session (old sessions for cwd untouched) |
| `--session <id|prefix|name>` | Target a stored session by exact id, unambiguous id prefix, or cwd-scoped name; with `--new`, the new session's name. An unknown reference is an error (no silent create) unless `--new` is also given |
| `--continue` (`-c`) | No-op explicit alias of the default resume behavior (the default already resumes) |
| `--list` | List sessions for current cwd |
| `--list --all` | List all sessions across all directories |
| `--drop [--session <ref>]` | Delete the referenced session, or — without a ref — the cwd's current session |
| `--agent <name>` | Override the primary agent for this run (by configured name) |
| `--escalation-agent <name>` | Override the escalation agent for this run (by configured name) |
| `--output-format text\|json\|stream-json` | Single-prompt mode only (ignored by the REPL); `text` (default) is unchanged, `json`/`stream-json` emit machine-readable output — see [docs/guides/tooling.md](../guides/tooling.md#machine-readable-output) |
| `--replay <id|prefix>` | Replay a recorded session through a local loopback server instead of a model — the stored turns are served verbatim (zero LLM cost, tools never execute) |
| `--turn-timeout <duration>` | Single-prompt mode only: hard wall-clock budget for the run (default `20m`, `0` disables). On expiry the turn fails with a named `turn budget of … exceeded (--turn-timeout, 0 disables)` error on stderr (exit 1), `stream-json` adds a `system/error` banner before the terminal `result`, and any text streamed before the kill is kept as partial output. TUI/session turns are bounded by `limits.turn_deadline_secs` instead |

**Resumed sessions in the TUI.** When the TUI starts on a stored session (the default for the cwd, or `--session`/`--continue`), the transcript is pre-populated with its prior user/assistant turns instead of the welcome screen, under a `[milk] resumed session …` banner. The window mirrors ACP's history replay: the first 10 and last 200 turns, each message capped at 8 KB, with a gap marker pointing at `/export` for the rest; tool calls and reasoning are not replayed. `--new` (and a session with no history) starts empty; `/new`, `/clear` and `/drop` keep the visible transcript as is.

---

## Configuration

`~/.milk/config.json` — see [docs/guides/providers.md](../guides/providers.md) for the full `agents`/provider field reference, [docs/guides/workflows.md](../guides/workflows.md#customizing-the-rules-block) for the `rules` block, and [docs/guides/tooling.md](../guides/tooling.md) for `agent_tools`/`mcp_servers`. This section covers selected root-level behavior fields; others exist and live in the guides and ADRs — `permissions`, `memory`, `loop_detection`, `remote_oversight`, `theme`, `show_tips`, `animations`, `direct_bash`, `need_expiry_hours`, `shell_binaries`, `disable_models_dev_lookup` and more are not covered here.

```jsonc
{
  "agent": "local",
  "agents": [ { "name": "local", "url": "http://localhost:8080", "model": "qwen2.5-coder", "provider": "local" } ],
  "escalation_agent": "claude", // built-in convenience fallback: a claude-cli entry named "claude" is always available, so it needn't be listed in `agents` above
  "primary_alternative": "lan-coder",     // optional (issue #596): agent name serving primary turns while `agent` is unreachable — same role, not a level-shift; unset = off
  "escalation_alternative": "claude",     // optional: the same for `escalation_agent`; recovery is automatic on the next turn's availability re-check
  "colorization": "balanced",
  "show_reasoning": true,
  "think_fold_default": "folded",
  "sticky_escalation": true,
  "copy_on_select": true,
  "max_shown_panels": 0,
  "config_consent": "strict",
  "queue_while_busy": true,
  "acp_resume": true,
  "experimental_lazy_history_management": false,
  "aws_auth_refresh": false,
  "update_check": true,
  "update_channel": "pre"
}
```

`agent` names the active primary backend; empty falls back to the first entry that isn't an external-process backend — the fallback scan skips `claude-cli`, `aider-cli`, `subprocess` and plugin entries (the first inference-server entry wins). `escalation_agent` selects which entry handles escalated turns (default `"claude"` — a default of convenience, not a recommendation) — a built-in `claude-cli` entry named `"claude"` is always available even if unlisted. `primary_alternative` and `escalation_alternative` are optional role-parity alternates (issue #596): while the configured agent is unreachable, the alternate serves the same role's turns and the configured agent resumes automatically on the next turn's availability re-check — see [docs/guides/providers.md](../guides/providers.md#role-parity-alternates-optional).

### `colorization` field

See [/colorize](#interactive-mode) above for the four modes and their behavior.

### `show_reasoning` field

The default for the ACP `think` session option: whether thinking/reasoning tokens relay to ACP clients as `agent_thought_chunk` updates (and are replayed in ACP history). The TUI always renders reasoning as foldable blocks — its fold state is independent of this field. See [/think](#interactive-mode) above.

### `think_fold_default` field

Unset (or `"folded"`) or `"expanded"` — the TUI's **starting** fold status for thinking blocks (issue #278): by default blocks arrive folded, exactly as before; `"expanded"` seeds each session so blocks arrive open and the turn-boundary tidy is opted out from the start. It seeds only — per-session fold actions (header click, Ctrl+T, `/think expand|collapse`) still win for the rest of the session, and it never re-couples `show_reasoning` (the data-plane relay toggle) to TUI display. A session switch (`/resume`) re-seeds the configured starting status. See [/think](#interactive-mode) above.

### `max_shown_panels` field

An integer cap on how many side-panel columns the width budget shows at once ([ADR-0098](../adr/0098-one-panel-layout-every-theme.md)). Unset or `0` (the default) = the width decides (`floor((width-40)/33)`); `1` keeps the one-column experience — every open panel groups behind the rightmost column's tab strip, still switchable by clicking — and higher values narrow an ultrawide layout. The cap applies to **every theme** (supermilk shares the same budget since the ADR-0098 port), never adds columns beyond what fits, and is read live on every layout pass, so a config save or `/reload` takes effect without a restart. See [operations — panels and width budget](../guides/operations.md).

### `config_consent` field

Unset or `"strict"` (the default) or `"open"` — how config self-writes behave when the process **failed to load a real config** (issue #404, [ADR-0101](../adr/0101-config-write-safety.md)): under `strict`, every save from an ordinary path (slash commands, ACP option updates, CLI config commands) is refused with a user-facing error until a successful load, a recovery from backup, or the init wizard's explicit rebuild clears the failure — a defaults()-derived config can never be persisted over a good one. `"open"` restores the legacy permissive behavior. Background bookkeeping stamps (`update_last_check`, `update_skipped_version`) bypass neither rule: they are written by a surgical re-read-single-key patch that only ever touches a file it just parsed. Every config save, patch and refusal additionally emits a `config_write` / `config_write_refused` observability event when OTel is enabled.

### `shell_history_cmd` field

The command used to dump the shell history that bang-mode (`!`) input navigates and searches — the corpus follows the input mode: in bang mode Up/Down and Ctrl+R/Ctrl+S work on the shell's history instead of milk's input history. Unset = a built-in per-shell incantation chosen from `$SHELL`: bash (`HISTSIZE=100000` + `history -r` + a full-range `fc -l -n 1 999999999`, rc-free), zsh (`HISTSIZE=100000 zsh -f`, `fc -R` — zsh consumes its own extended histfile format — + full-range `fc -l -n 1`, empty-tolerant), fish (`fish history`). The explicit `HISTSIZE` and range are load-bearing: the bare listings print only the last ~16-17 events and zsh loads at most 30, which silently truncated the corpus (a 23k-line histfile returned 17 lines). The histfile is located from `$HISTFILE` or the shell's default and is never parsed by milk — format knowledge stays inside the shells. Set `shell_history_cmd` for anything else (atuin, nushell, a custom `HISTFILE` location): it runs via `sh -c` with `HISTFILE` in the env and must print bare commands, one per line, on stdout. Commands milk executes itself (bang runs, allow-listed direct-bash runs) are recorded to `~/.milk/shell_history` and merged on top of the dump, so reverse search sees milk's most recent run first. In the search prompt, arrow keys leave the search keeping the current match (left/right place the cursor in it), and erasing the query to empty restores the input as it was when the search started. An empty corpus surfaces a single dim hint and never blocks input. The zsh dump is a value stream — one `0x1e`-separated record per history event, multi-line commands intact — while bash's listing is one line per entry; an override must print bare lines (one per entry) or `0x1e`-separated records on stdout.

### `copy_on_select` field

Default `true`. Releasing the mouse after a drag selection (transcript, side panels, or the live-attach view) copies the selected text to the clipboard immediately and shows the `copied N chars` status-bar feedback, instead of waiting for a right-click or Ctrl+C. The highlight is cleared after the copy, so a following right-click pastes. A plain click without a drag never copies. Set `false` to opt out and keep the selection until a right-click or Ctrl+C. Hot-reloaded.

Independently of `copy_on_select`, dragging a selection past the top or bottom of the transcript, a side panel or the live-attach view scrolls that view (about 20 lines/s while the pointer rests outside) and extends the selection with it. Releasing outside the view ends the drag.

### `remember_panel_state` field

Default `true`. When `true`, a manual side-panel toggle (`/panel <name>` or F1-F6) is a durable preference: the open/closed state of every panel is saved to the folder-bound `~/.milk/panel-state/<name>-<hash>.json` and restored at startup — as *startup layout* only (ADR-0087 amending ADR-0078): a restored choice never seeds the manual override, so new content still auto-opens the panel it belongs to. Only manually toggled panels are saved — auto-opened state is transient. In a session the in-session veto follows ADR-0059 either way: a close sticks exactly while the content it was dismissed over stays live (task store drained, jobs finished, workflow done, percept store emptied), then re-arms auto-open for the next content. When `false`, panels are session-only with nothing read or written. See [ADR-0078](../adr/0078-persisted-panel-state.md) and [ADR-0087](../adr/0087-panel-auto-open-master-switch.md).

### `panel_auto_open` field

Default `true`. Master switch for content-driven panel auto-open (ADR-0087): with it on, panels open themselves when their content becomes active (a task is created, a background job spawns, a workflow starts, percepts arrive), the memory panel follows its content-driven startup default, and manual closes stick per the ADR-0059 rule above. With it off, panels open only on an explicit `/panel <name>` toggle (or F1-F6) — no auto-opens, no toasts, no startup opens. Toggled by `/panel autoopen [on|off]`, which writes this key.

### `config_editors` field

Ordered list of editor commands tried by `/config open` and `/open`; first found on `$PATH` wins. Env vars (`$EDITOR`, `$VISUAL`) are expanded before lookup. Default: `["$EDITOR", "$VISUAL", "nano", "vim", "vi"]`.

### `max_background_agents` field

Maximum concurrent `spawn_background_agent` jobs (ADR-0043) per session; non-positive or unset falls back to `3`. See [docs/guides/operations.md — Background sub-agents](../guides/operations.md#background-sub-agents).

### `background_agent` field

Default agent for user-started background jobs (`/bg start`, Ctrl+Enter while busy): an agent name, or `primary` / `escalation`. Unset keeps the escalation agent's inference-server backend, else the primary's. The TUI still asks per job (blank answer = this default); `/bg start --agent <name>` skips the question. See [docs/guides/operations.md — Background sub-agents](../guides/operations.md#background-sub-agents).

### `background_agent_timeout_minutes` field

Per-job hard timeout for a `spawn_background_agent` job (ADR-0043), in minutes, once it starts executing; non-positive or unset falls back to `20`. See [docs/guides/operations.md — Background sub-agents](../guides/operations.md#background-sub-agents).

```json
"config_editors": ["code --wait", "$EDITOR", "nano"]
```

### `update_check` field

Whether milk checks GitHub for new releases at startup (TUI and `milk serve --acp`). Checks are additionally throttled to one per 24h via `update_last_check`, and a release suppressed with `/update skip` is remembered in `update_skipped_version`. Default: `true`.

### `update_channel` field

Which releases count as updates: `"pre"` (default) includes pre-releases, `"stable"` only final releases.

### `acp_resume` field

Resume-by-default adoption over ACP (`milk serve --acp`): when on (the default), `session/new` adopts the working directory's most recent stored session — with mandatory bounded history replay and a one-line notice — instead of starting empty. It is the TUI's `--continue` default mapped onto the entry point ACP clients actually call. Set `false` for strict-spec behavior (`session/new` always starts fresh); the per-request escape hatch is `_meta.milk.fresh: true`. Full semantics in [docs/reference/acp-integration.md — Session resume, list, and history replay](acp-integration.md#session-resume-list-and-history-replay).

### ACP session parity

The TUI and `milk serve --acp` share one session model — one conversation per working directory — and one session store, so a conversation continues the same way whichever surface opens it: TUI `--continue` ≈ ACP `session/new` adopting (the `acp_resume` default), TUI `--new` ≈ `acp_resume: false` or a per-request `_meta.milk.fresh: true`, and the in-chat vocabulary is one set on both surfaces: `/sessions` (renamed from `/list`), `/new`/`/clear`, `/resume <id|prefix|name>` ≈ `session/resume`, `/drop`. Over ACP a switch rebinds the conversation's store session behind its fixed wire handle (view rebinding — see [ADR-0051](../adr/0051-acp-conversation-view-rebinding.md)). Session management over ACP (`session/list`/`resume`/`close`/delete, the session slash commands, `/export [--no-reasoning] [session <id|prefix>] [json|<path>]`) and standard chat-history replay are specified in [docs/reference/acp-integration.md](acp-integration.md).

### `experimental_lazy_history_management` field

When `true`, agent context is built lazily: only the current agent's own turns and user turns directed at it are included verbatim; contiguous blocks of other-agent turns collapse into a placeholder (e.g. `[escalation]: (14 turns omitted)`), retrievable on-demand via `get_session_context`. Significantly reduces context size for sessions with heavy cross-agent activity. User turns always show `[user to <agent>]` labels regardless. Default: `false`.

---

## Streaming

Both agents stream output in real time: SSE from OpenAI-compat APIs (`stream: true`), AWS binary event-stream from Bedrock Converse, or NDJSON from Claude's `--output-format stream-json`. milk relays tokens to stdout as they arrive.

---

## Backlog

- Planning mode (offline, no LLM execution)
- Demotion from escalation back to primary mid-session
- Web UI / TUI
- MCP stdio transport for local tools ✓ (done)
- Multi-user / daemon mode

---

## Acknowledgments

milk's prompt/context-management and loop-detection design was informed by studying (not copying
code from) other coding-agent harnesses — independent implementations compared directly against
milk's own, not ports:

- **[Claude Code](https://claude.com/claude-code)** — the escalation-agent subprocess milk drives via `claude --print`, and the reference for milk's own project-instruction loading (AGENTS.md/CLAUDE.md).
- **[MiMo-Code](https://github.com/XiaomiMiMo/MiMo-Code)** (Xiaomi's fork of OpenCode) — compared for loop-detection thresholds (the doom-loop gate, n-gram repetition monitor), prompt-caching breakpoint strategy, and checkpoint/distillation memory design.
- **[OpenCode](https://github.com/anomalyco/opencode)** — compared for `AGENTS.md` project-instruction loading, sub-agent context isolation (`ForkContext`), and prompt-caching strategy.
- **[Aider](https://aider.chat/)** — its [repo map](https://aider.chat/2023/10/22/repomap.html) design informed `project_map`'s outline contract (definition lines, never bodies) and its reference-ranked budget pruning, plus the `project_map_context` push/hybrid (ADR-0081).

The full comparison (findings, what was and wasn't adopted, and why) lives in a design analysis
kept out of this published site — see `docs/internal/analysis/prompt-context-management-review.md`
in the repository on [GitHub](https://github.com/scoutme/milk).
