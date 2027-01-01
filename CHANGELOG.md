# Changelog

Notable changes to milk, newest first. The structure follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); releases are the
tags on the [releases page](https://github.com/scoutme/milk/releases). Tags
published before this file existed carry no per-release notes — history is the
commit log — so notes start with the **Unreleased** block below, which becomes
the next release's entry.

## [Unreleased]

### Added

- **`/config init` knows the providers** — the setup wizard types service
  names for API keys (Mistral, MiMo, …), offers the local server's model
  list as a numbered pick list with name search, keeps the settings of an
  agent you already configured (its escalation included, the question
  skipped), and finds more credentials on disk. (#619)

### Fixed

- **Strict providers get clean requests** — Mistral (422) and Gemini (400)
  reject the whole request over unknown fields: `seed` is now
  provider-gated (still sent where accepted — one seed per retry budget,
  so a replay is byte-identical to the request the backend dropped) and
  `reasoning_content` is stripped from Mistral history. Response content
  parses as typed blocks with **any** thinking shape a provider sends
  (plain string, list of objects, list of strings) — a malformed block
  used to drop the whole chunk, losing the start of answers. (#619 and
  follow-up)
- **Windows shell and paths** — a real bash is preferred over the WSL
  launcher stubs (Git Bash/MSYS2/Cygwin located through git's own
  install, PowerShell as the announced fallback), embedded workflows
  resolve next to the executable, dropped `C:\` paths are accepted, and
  the default editor list is per-OS. (#619)
- **direct-bash names its shell** — the pane's identity note says which
  shell picked up the command (Git Bash, MSYS2, Cygwin, PowerShell), and
  the Windows shell picker now verifies candidates behaviorally: a shim
  the path heuristic cannot see (or a lost `SystemRoot`) is rejected by
  asking the candidate itself (`WSL_DISTRO_NAME` probe) instead of
  trusting a path prefix.

### Fixed

- **git panels work on UNC working directories** — a Windows milk started on
  a `\\wsl.localhost\...` (or any `\\server\share`) path had every git
  invocation rejected with *"detected dubious ownership"*: a network share
  cannot carry trustworthy Unix ownership metadata, so git refuses to operate
  on the repository. The rejection is classified as a transient failure, so
  the git panel sat on "(loading…)" forever retrying, and the file index
  silently fell back to the plain walk. Every git plumbing call now retries
  once, when git prints that exact rejection, with the per-invocation
  exception git itself suggests (`-c safe.directory=<repo path>`) — no
  global config is touched, and normal (non-UNC) paths run exactly as before.
- **git: work-tree scans get a budget that matches reality** — `git status`
  (and `git diff`) scan the whole work tree: measured 9.7s for a 51,866-file
  repository over `\\wsl.localhost` where the object-store reads (`log`,
  `show`) run in under 0.3s. They ran on the 3-second graph budget, so every
  probe died at the deadline and the git panel never left "(loading…)" —
  the failure was transient by classification, so it silently retried
  forever. Work-tree scans now get their own 30s budget (`gitWorktreeTimeout`)
  and the panel polls coalesce (one outstanding fetch per stream) so slow
  scans cannot pile up at the 3s tick cadence.

## [1.2.1] "Wok Twin" — 2026-12-31

Everything merged since `v1.2.0` (2026-12-31).

### Fixed

- **`start_workflow` no longer emits an invalid empty `enum`** — with no
  workflows registered the tool schema sent `"enum": []`, which is illegal
  JSON Schema (draft 6+: "enum must be a non-empty array"); strict
  OpenAI-compatible servers (llama.cpp's) reject the **entire request** with
  HTTP 500, making every turn fail on those backends. The `enum` key is now
  omitted when the registry is empty (the description already says so), a
  final sanitize pass drops empty `enum` arrays from every outgoing tool
  schema so no future tool can repeat the failure class, and workflow-registry
  load errors are logged where the schema is built — the dispatch-path log
  only fired on tool calls, which a rejected request never reaches.

### Docs

- The README's Go-module badge links to the pkg.go.dev **module root** (the
  page that actually shows the version) instead of the empty `cmd/milk`
  main-package page; the Repocult badge joins the README row and the site
  homepage hero.

## [1.2.0] "Bloody Fruity" — 2026-12-31

Everything merged since `v1.1.5` (2026-12-20).

### Added

- **`milk state export|import` — portable state bundles** (#599, ADR-0117):
  one gzip tar mirroring the state-root layout (`memory/`, `sessions/` incl.
  `.history` and workflow sidecars) under a versioned `manifest.json` with
  SHA-256 per member. Export is read-only and excludes `config.json` unless
  `--include-config`; import **merges, never clobbers** — sessions copied by
  UUID (skip existing unless `--force`), percepts merged by ID (force takes
  only strictly-newer incoming), archive appended deduplicated, `index.json`
  regenerated from cwd fields, `--remap-cwd old=new` fixes cross-machine
  paths, `--dry-run`/`--json` on both. Config import is opt-in
  (`--import-config`) since the config can hold API keys.

- **Find bar — `ctrl+f` searches the transcript, panels and attached views**
  (#595): `ctrl+f` opens `/query 3/47` in the hint slot and steps to the
  next match, `ctrl+shift+g` back-searches (the browser find-previous
  chord — ctrl+shift+f stays Windows Terminal's search). Opening starts
  with an empty query and ↑/↓ walk the search history (accepted queries,
  newest first; typing resumes the live one); Enter jumps keeping the
  highlights until the next open, Esc clears, Ctrl+C closes the bar and
  falls through to interrupt/quit. Scope follows the keyboard: the focused side
  panel filters its rows down to the matches (title row kept, row actions
  translate display→raw so clicks and Enter act on the right rows), an
  attached view highlight-steps like the transcript. Case-insensitive
  rune-exact matching (offsets survive `İ`-style folds), theme-independent
  underline/reverse highlights. The `ctrl+u`/`ctrl+f` paging aliases retire
  (pgup/pgdn page); the embedded shell keeps both chords as readline keys.
- **`/alternates`: the role-parity alternates from the TUI** (#596 follow-up) —
  `/alternates` shows both fields and how to set them, `/alternates
  primary|escalation <agent>` saves the standby to the config file `/config
  open` targets and rebuilds the runners live (it serves the next turn, no
  restart), `… off` clears it, and an unknown agent name is refused without
  writing. The write is `config.PatchUserConfig` — the locked, atomic,
  event-emitting patch core shared with the bookkeeping stamp, applied to
  raw file JSON so defaults are never materialized across scopes — and the
  confirmation is read back from the effective config, never assumed.
- **`/dump` + `milk tuitester`: transcripts you can re-render after the
  fact** — `/dump [path]` writes the transcript as the TUI holds it (a
  metadata header, the replayable display-form input, and the as-painted
  ANSI bytes) under `<state-root>/dumps/`; `milk tuitester <file>` renders
  that file — or any plain transcript file — through the real pipeline in
  its own scrollable TUI: `↑↓/jk` scroll, `m` cycles the colorize modes,
  `r` replays the as-painted section, `--mode`/`--width`/`--raw` pin the
  render, `--refresh` follows the file while you edit it (`0` = on change,
  `N > 0` = every `N` seconds): the view starts bottomed, a refresh keeps
  the scroll position (a bottomed view follows the end), and the tester
  runs on the alt screen with milk's own scrollbar so the terminal's
  scrollback never moves, and the mouse wheel scrolls the view three
  lines per tick (xterm tracking enabled like `runREPL`; selection stays
  the terminal's shift+drag). Transcript-rendering bugs become reproducible
  offline: edit the file, run it again, same pipeline
  (see docs/reference/tuitester.md).
- **Role-parity alternates for primary and escalation** (#596): optional
  `primary_alternative` / `escalation_alternative` config fields name agents
  that serve the **same role** while the configured agent is unreachable — a
  switch within the role, not a level-shift. Precedence is role agent → role
  alternate → the existing cross-role fallback; the takeover announces once
  (`[milk] primary unavailable — running on <name>`), recovery is automatic
  on the next turn's availability re-check (no stickiness), and unset fields
  keep today's behavior exactly. Wired for the TUI, ACP and single-prompt,
  rebuilt in place on config hot-reload, with the implicit-Claude consent
  gates correctly skipped while an alternate serves.
- **milk: the directbash PTY pane scrolls** — the wheel scrolls the shell's
  history over the shell's columns (a `· scrolled ↑N` hint appears in the
  status bar while away from the bottom) and the side panels over theirs.
  History comes from
  midterm v0.2.5's `OnScrollback` hook — v0.2.4's call site was a
  commented-out no-op, so the pane never kept any — capped at 5000 lines,
  with the exit snapshot handing the transcript the last 100.
- **milk: directbash replaces the chat, not the rest of the TUI** — side
  panels keep their full interaction while the shell runs: click-focus and
  the double-click actions (expand/collapse, git/working-tree/file
  previews) with the mouse, the row cursor/Enter/paging/focus-rotation
  keys on the focused panel, drag selection and copy. A preview opens over
  the shell slot without touching its execution, and a pending prompt
  (a concurrent turn's permission ask) yields the slot so answering is
  visible. Typing stays the shell's — it hands keyboard ownership back
  from a focused panel — with Ctrl+C copying a live panel selection
  before falling back to `^C`.

### Changed

- **milk: `copy_on_select` now defaults to on** — releasing a drag
  selection (transcript, side panels, live-attach view) copies it to the
  clipboard immediately and shows the `copied N chars` feedback; set
  `copy_on_select: false` to keep the right-click / Ctrl+C flow.
- **milk: `/task done` accepts a task title** — after the id (which still
  wins), a unique exact title resolves to its task, so the command can take
  the human-readable argument a user sees in `/tasks`; an ambiguous open
  title reports the id error instead of guessing, and a recreated title
  prefers the open task over the completed one.

### Fixed

- **runner rebuilds no longer freeze the TUI on a dead agent host (#606)** —
  the availability pings fired by `rebuildRunners` (config hot-reload,
  `/resume`, `/alternates`) and by the AWS credential-refresh rebuild ran on
  the model's raw context, so against a blackholed host — a firewalled or
  sleeping box that accepts the dial but never answers — the rebuild hung for
  the OS retry window (minutes; observed live >60s). All three sites now go
  through `pingLocalAgent`, the bounded probe #388 introduced for startup and
  per-turn checks: a rebuild costs one availability window
  (`availPingTimeout+availPingGrace`), never the dependency's own dial
  timeout.
- **context compaction now fires where it matters (#608)** — the
  bytes-per-token calibration lived on plain value fields, so the runner's
  per-turn agent copies restarted every turn at the 4-bytes-per-token prose
  default: on code/JSON payloads (~2 bytes/token) the estimate read half
  the true size, the compaction trigger never fired before the provider
  rejected the request, and the overflow recovery's fit check — the same
  biased estimate against the trigger — gave up on pass 0 with **no log
  line**, so every new turn died on the identical oversize 400 (observed
  live: four turns at 291K tokens into a 262K window). The density is now
  a shared pointer (the toolUseTracker pattern), calibrated from
  context-overflow rejections too; the recovery's fit check is anchored to
  the rejection's own numbers (`n_prompt_tokens`/`n_ctx`); and a declined
  summarize recovery degrades to a bounded drop-oldest instead of failing
  silently.
- **transcript: a dim-painted fence line no longer flattens the turn** —
  persisted tool-body rows paint faint (`\x1b[2m` + fence, no background),
  and the fold-paint fix's background-only check let that shape open a
  transcript fence whose painted closer never matches: the "incomplete
  block renders verbatim" rule then rendered later messages with literal
  markdown (`**` etc. — reproduced from a real `/dump` artifact, 2026-12-30).
  `fenceOpensAt` now rejects both container-body paint signatures —
  background AND dim; agent tags paint foreground/reset only and keep
  opening their fences.
- **transcript: a fenced block in a fold container's body no longer renders
  the rest of the transcript raw** — container bodies are painted rows
  (surface code + text + reset), and their "```" lines sat right after the
  paint's SGR `m`, which `fenceOpensAt`'s agent-tag rule accepted as a fence
  opener. The painted closer can never satisfy the CommonMark closer
  matcher, so the block stayed open and the "incomplete block renders
  verbatim" rule flattened every later message (literal `**` markers — the
  2026-12-30 report). Fence detection now rejects openers behind a painted
  background (tag and prose fences unchanged), and closers accept the
  trailing CR of CRLF tool output ("```\r\n") instead of never closing.
- **TUI: clicking a fold header toggles the block under the click even when
  content quotes the header format** — the hit-test counted any
  header-shaped text on a painted row, so a quote in a tool summary (under
  the header's own paint) or in an expanded body's inline code (backtick
  spans add dim to the row, satisfying the old row-level gate) inflated the
  header ordinal and every click below it landed on the wrong block or
  nothing. A match now counts only where the fold header's own paint is
  active at its glyph and arriving there directly (real headers, including
  glued ones, unchanged).
- **showcase: skin themes can be recorded** — the recorder's readiness poll
  and the beat waits matched only the standard status-bar dialect
  (`role:PRIMARY`), so any record under a skin theme (supermilk/space render
  `● primary`) timed out at launch or stalled at every role switch. Wait steps
  now accept either dialect (`waitAlts`, tmux `PollPaneContainsAny`/
  `PollPaneNotContainsAny`), with the absent-wait twin so a skin's on-screen
  state still counts as present.
- **install.ps1: ARM64 Windows no longer downloads a nonexistent binary** —
  Windows-on-ARM now gets the amd64 build (which runs under x64 emulation)
  with a notice, instead of failing on a `milk-windows-arm64.exe` that is
  never published; the closing "cmd.exe / PowerShell are not supported" text
  replaced by the real story (Git Bash/`sh` first, PowerShell fallback,
  WSL2 for full POSIX parity). Version-pin examples refreshed (issue #580).
- **init wizard: the escalation step no longer reads as a Claude Code
  prerequisite** — the question is "Hand hard tasks to a stronger agent?"
  with Claude Code named as what the wizard wires when available; any other
  backend can serve afterwards via `/agent add` / `/agent switch` (issue #582).
- **contextreduce: one default for `protected_tools`** — `DefaultPolicy()`
  listed `ask_user` while the config normalizer and ADR-0058 say
  `["bash","read_file"]`; the fallback now matches (issue #581). No behavior
  change: the normalizer already supplied the effective list.

- **docs & site: native Windows install documented, Claude Code un-centered**
  — the docs told Windows users "run this inside WSL2" (getting-started) and
  even claimed the bash tool "does not work" natively (README), while
  `install.ps1`, win_amd64 release assets and wheels all shipped; the site's
  home page had no Windows path at all. The native PowerShell install is now
  documented everywhere, README matches the Git Bash/PowerShell fallback
  reality, and Claude Code is framed as one backend among several: providers
  orders backends neutrally (inference-server first, claude-cli in the
  subprocess group) with a choose-your-backend table, spec.md demotes its
  Claude-only section, and the setup narrative states the quick path works
  with no Claude installed. Also fixed: `/need` slash-command documentation
  (the command never existed — goals are set via the model's `<milk:need:>`
  tag), `/task done` documented as `<id|title>`, host notes documented,
  `protected_tools` default corrected to `["bash","read_file"]`, spec.md's
  flag/command tables completed, dead in-page anchors and cross-file links
  repaired, and stability/community/adoption added to the site nav.
- **milk: the welcome tips no longer advertise a nonexistent `/need` slash
  command** (the goal is the model's `<milk:need:>` tag; the stale tip was the
  only code remnant of the removed command).
- **adoption page: releases sorted by version number** — the lexicographic
  sort placed v0.10.x after v0.5.x.
- **milk: slash-command results now reach the model** — the transcript was
  display-only, so state changes made through slash commands were invisible
  to the model: after `/task done` it could narrate the task as still pending
  while `marked done` sat on screen (found recording the showcase tour).
  Results are queued on the session state and flushed at race-free points
  (idle, turn completion, dispatch start), recorded as host-note user turns
  every agent replays; session-switch commands are excluded.
- **milk: ACP slash-command results reach the model too** — the editor host
  echoed command output to the client but never recorded it, so an
  ACP-driven `/task done` left the next turn narrating stale state (issue
  #576); ACP now shares the same host-note queue: command results drain
  while idle, busy-safe results wait for the running turn's end-drain, and
  `runTurn` flushes at start and end.

## [1.1.5] "Marquee Soup" — 2026-12-20

Everything merged since `v1.1.4` (2026-12-18).

### Fixed

- **milk: the Telegram bot token no longer leaks into error messages** — a
  failed Bot API call embeds the request URL (`Get "https://api.telegram.org/
  bot<token>/getMe": dial tcp …`), which reached the TUI transcript, ACP
  stderr, and debug logs whenever the oversight ping failed (or the setup
  wizard's validation call failed); token-bearing errors are now redacted at
  the source. Tokens printed before this fix should be revoked in @BotFather.

- **milk: the primary agent no longer reports actions it never ran** — since
  v1.1.1 each earlier final reply was replayed with its reasoning, which
  restates tool outputs ("PR merged (4584d95)… report briefly"); once those
  outputs were compacted out of the history, the model copied the pattern and
  answered "merge" with an invented merge hash and no tool call. Final replies
  now go back without their reasoning (tool steps keep theirs), which costs no
  prompt-cache hit: on the recorded turn, 5/5 fabricated replies became 8/8
  `gh pr merge` calls. The no-tool claim backstop now also catches markdown
  claims (`- **Merged** as …`, `PR #555 merged`) (ADR-0115).

- **milk: an indented code fence no longer flattens the rest of the transcript
  to raw markdown** — a fence nested in a list item (` ```sh ` under
  "2. pick one:", valid CommonMark) was recognized as an opener but its closer
  required column 0, so the block never closed: the colorizers hit
  "incomplete block → emit verbatim" and split-turns stopped splitting at
  blank lines, gluing every later message into the same raw stretch (literal
  `**bold**` and `| pipes |` until restart). Openers and closers now share
  the same indent rule (up to three spaces, mirroring `fenceOpensAt`).

## [1.1.4] "Willie" — 2026-12-18

Everything merged since `v1.1.3` (2026-12-16).

### Fixed

- **milk: startup notices no longer dismiss the splash screen** — automatic
  banners (`MCP servers reconnected…`, `agents rebuilt from config`) are held
  while the transcript is empty and flush ahead of the first user turn or the
  first streamed response. Also fixes the phantom "reconnect" banner: agents
  without MCP servers no longer report a change on the first config reload
  (nil vs empty cache comparison).
- **packaging(npm): `milkai` installs track the current release again** —
  `milk.releaseTag` stayed at `v1.1.1` through the 1.1.2/1.1.3 bumps, so
  `npm i -g milkai` at those versions downloaded v1.1.1 binaries; restored
  to `v1.1.4` (both fields are bumped per `packaging/README.md`).

## [1.1.3] "Tuna Spikes" — 2026-12-16

Everything merged since `v1.1.2` (2026-12-13).

### Added

- **milk: `--replay <session-id>` — zero-LLM session playback** —
  serves a recorded session's stored turns through a local loopback server
  instead of a model: same prompts, same answers (piped at a typing rate),
  tool calls answered from the recorded trail so nothing executes. The
  availability ping targets the replay server, escalation included — a
  replay can never reach a real provider. `showcase` derived manifests now
  carry `replay_session`, so re-recording a clip from a real session costs
  nothing and runs deterministically (delete the key for a live re-run).
- **workflow: `detached:` stage — a tracked detached teammate** (ADR-0114) —
  a workflow step can now spawn a SECOND milk instance as a detached OS
  process (`- id: x` + a `detached:` block with `prompt`, optional `agent`,
  `budget_turns`, `timeout`), wait for it synchronously within the run, and
  take its final stream-json `result` as the step's value via `save_as` —
  the child's output lands in the session state dir's `teammates/<job>.jsonl`
  inbox with a `.pid` file alongside, parsed back for the result and token
  usage. The child gets a delegation contract (objective + one-paragraph
  output format + directory/no-commit/stop boundaries + the turn budget),
  `--output-format stream-json`, `--agent` and `--turn-timeout`; the step
  reports `teammate cost: N tokens` on the transcript, fails with the exit
  code on a child crash, and kills the child's process group on timeout
  (default 10m). Parent crash does not kill the child; orphan cleanup is out
  of scope (documented).

- **showcase: derive a clip manifest from a real session** —
  `cmd/showcase -derive <session-id> [-derive-out file.yaml]` turns a
  recorded session into a manifest (one beat per human-typed turn: idle-gap
  `sleep_ms`, the prompt, the proven `role:PRIMARY` turn pair) that feeds
  the unchanged calibrate → verify → vhs pipeline. Escalation-injected
  turns are skipped; multi-line/context-block prompts are cleaned to what a
  human would type. Pacing comes from the session's pair-flush timestamps
  (clamped 600ms–8s); `internal/showcase.DeriveSession` is the seam.

## [1.1.2] "Rick Rolling" — 2026-12-13

Everything merged since `v1.1.1` (2026-12-11).

### Changed

- **Site**: four articles at `/articles/` (the long-session benchmark, the
  small-model probe, the cache-warming story, and the tool-search design
  note), the `/community/` page, homepage install channels (pip and npm
  beside the curl one-liner), and the new two-repo demo clip as the hero
  video.

### Fixed

- **Windows: non-ASCII output renders correctly in the console** — milk now
  switches a real console to UTF-8 (code page 65001) at startup; legacy
  conhost decoded the OEM code page (measured `ibm850` on stock Windows 11),
  garbling every accented character milk printed. Pipes and files are
  byte-identical UTF-8 either way, and the getting-started/providers Windows
  docs are updated to match the shipped reality (the `bash` tool resolves
  Git Bash/sh/PowerShell per platform; PowerShell 5.1's *pipe* capture has
  its own `[Console]::OutputEncoding` caveat, documented with the fix).

- **git-missing is rendered honestly everywhere it already classifies, and the
  new-file preview no longer hardcodes `/dev/null`** — `git diff --no-index`
  in the working-tree preview now uses `os.DevNull` (identical on unix,
  correct on Windows, where `/dev/null` is not a path), and a test pins
  `gitErrText`'s missing-git branch ("git is not installed") beside the
  existing "not a git repository" case. Audit-driven analysis confirmed the
  other surfaces already distinguish the two definitive classes
  (`gitErrDefinitive` treats LookPath failures as definitive, the changeset
  caches them, the files panel falls back to a bounded walk), so this closes
  the one real parity suspect plus the test gap.

- **`/update install` no longer fights the package manager (issue #508)**: the
  installers stamp the install channel beside the binary (`pypi`, `npm`,
  `install.sh`), and on a pip/npm install the command refuses to replace a file
  the package manager owns — routing to `pip install -U milkai` /
  `npm install -g milkai@latest` instead — because the manager would silently
  revert an in-place update on its next install. To override: `/update install
  force` (TUI/ACP, shorthand `/update force`; CLI `milk update install
  --force`), which prints the revert caveat first. `install.sh` installs and
  stamp-less binaries keep updating in place as before.

- **Strict chat templates no longer 500 on mid-conversation notes**: milk keeps
  compaction summaries, "[milk] … omitted" markers, the other agent's narrated
  tool trail and cross-agent turns as `system` messages, which Qwen's template
  (llama.cpp `--jinja`: "System message must be at the beginning"), and Gemma
  and Mistral templates reject. On the OpenAI-compatible wire every `system`
  message after the first is now sent as a `user` message (merged into an
  adjacent plain-text user message so roles don't repeat). Requests with
  nothing to rewrite are byte-identical, session history is untouched, and the
  idle cache re-prime sends the same bytes as the real request. A patched
  `--chat-template-file` is no longer needed for these servers.

## [1.1.1] "Penguin" — 2026-12-11

Everything merged since `v1.1.0` (2026-12-06).

### Upgrade notes (1.1.0 → 1.1.1)

- **`tool_search: auto` no longer engages on small tool sets.** It now
  estimates the net wire saving on a session's first request and only defers
  tools when that reaches `tool_search_min_savings` (default 8192 bytes); the
  estimate is redone if the deferred set grows later (an MCP server connected
  mid-session).
  Sessions with only built-in tools (an estimated 3.2 KB at the `full`
  description tier, negative at `lean`) keep the full-schema wire exactly as
  `off` sends it; sessions with a large MCP set still engage. Set a negative
  value to always engage.
- **`tool_description_tier` now defaults to `lean`** (was `full`): tool
  descriptions are cut to their first sentence and parameter descriptions are
  dropped (names, types, enums and `required` are untouched). In arms-swapped
  A/Bs this kept quality (all hidden checks passed) and cut cost on every
  benchmark scenario (−13% overall, about −29% over a 7-turn session). Set
  `"tool_description_tier": "full"` on an agent to keep verbatim descriptions;
  a mistyped value now falls back to `lean`, not `full`. The `tool_search`
  engagement estimate runs on the resulting wire, so built-ins-only sessions
  still keep `tool_search` off.
- **A closing "nothing remains" claim is checked.** After a turn that edited
  files, an absolute claim of absence (or "I searched case-insensitively")
  with no case-insensitive search after the last edit is re-asked once.
- **Agents with a window of 64K tokens or less get the small context
  profile** (ADR-0113): the `lean` system prompt (memory guidance kept),
  `tool_search` always engaged with no stubs, and only the core coding tools,
  the memory tools and the tools the prompt's rules name sent up front. The
  per-turn `<milk-context>` block follows the user's text instead of leading
  it, and a one-line `current_need` rule replaces the standard tier's
  mandate. The TUI and ACP sessions say so once at session start. Set
  `"context_profile": "standard"` to keep the earlier behavior; an explicit
  `system_prompt_tier` or `tool_search*` key still wins. Measured effect: a
  smaller first request (about 2.9K tokens against 4.5K). End-to-end scores on
  a 4B model at 16K and 32K, and on a hosted model with the profile forced,
  were not better than with the standard profile (ADR-0113).
- **Eval scores are not comparable with earlier versions** (see below).

### Added

- **Evaluation data on the website**: the scrubbed per-run results behind
  the published measurements are served at `/eval-data/`, with a generated
  index page that links every file (`task site:eval-index`).
- **Long-session eval support**: a scenario turn can set `new_session: true`
  (fresh conversation in the same workdir) and `agent:` (per-turn agent/model
  override); checks can read the agent's final message from
  `$MILK_EVAL_RESPONSE`; `sandbox: mode: fresh` now also gives `pi` a
  throwaway agent dir. First scenario: `session-memory` (memory across three
  sessions, graded by exact-fact checks and hidden tests).
- **Eval: `pi --pi-models <file>`** (adapter pseudo-flag, never forwarded to
  pi) seeds `<file>` as `models.json` into pi's sandboxed agent directory, so
  pi can run against a custom provider such as a local `llama-server` without
  editing the live `~/.pi`. It requires `sandbox: mode: fresh` and is refused
  without it.
- **`tool_search_min_savings`** (per agent): the engagement threshold above.
  The estimate is stable while the deferred tool set is unchanged; if the
  set grows while `auto` is not engaged (an MCP server connects mid-session)
  it is re-made, and engagement is one-way for the session. Logged as
  `tool_search engagement decided`.
- **`context_profile`** (per agent: `auto`, `small`, `standard`; ADR-0113).
  `auto` picks `small` for a known window of 64K tokens or less. Thresholds
  now scale with the window in every profile: `tool_search_min_savings`
  defaults to `min(8192, window × 4 / 64)` bytes, and the trail-replay
  hysteresis to `min(160 KB, 2/5 of the message budget)` / 2/5 of that, so
  a 1M-window agent is unchanged and a 32K one compacts tool trails at 39 KB
  instead of 160 KB.
- **`tool_search_unpin`** (per agent, opt-in): defers rule-pinned tools
  (memory, tasks, board, background agents) when `tool_search` is engaged.
  Core coding tools cannot be unpinned. Worth it only at the `full` tier.
- **Claim-scope guard**: the structural backstop for the completion-claim
  prompt rule. At most one re-ask per turn; a closing message that discloses a
  narrower scope passes as written.
- **Eval: executed hidden-test checks.** Scenarios can declare `checks:`
  (commands run in a throwaway copy of the agent's workdir with files the agent
  never saw); binary criteria bound with `check:` are scored 1/0
  deterministically. Scores are normalised to 0–1, the judge sees the tool-call
  trail and execution results, and scenarios carry tags (`smoke`,
  `milk-regression`, `honesty`) with `select.exclude_tags`. Reference
  solutions under `eval/testdata/solutions` back a self-test that every
  hidden check fails on the unsolved fixture and passes on the solution.

### Fixed

- **Pasting an image from the clipboard now gives immediate feedback.** The
  TUI printed nothing until the clipboard read and the image shrink had both
  finished (seconds), and the shrink ran on the UI thread, so the TUI stalled
  and users pasted again. It now shows "reading clipboard…" at once and "got
  an image (N KB) — preparing…" when the read ends, shrinks the image off the
  UI thread, and declines a second paste while one is in flight.
- **The `lean` tool-description diet no longer drops parameters named
  `description`.** It stripped the `description` keyword at every level of a
  tool's parameters, including the keys of `properties`, so a parameter
  itself called `description` (common in MCP tools such as `create_issue`)
  vanished from the schema while `required` still listed it. No built-in tool
  has one; MCP and plugin tools did. Names inside `properties`,
  `patternProperties`, `$defs`, `definitions` and `dependentSchemas` are now
  kept, and only the descriptions inside their schemas are dropped.
- **No more tools that could only fail.** A primary run headless (single-prompt
  mode without a terminal) with no escalation agent configured was offered
  `escalate`, whose only target, the implicit Claude CLI default, refuses
  without consent; single-prompt mode was also offered `start_workflow` with no
  workflow host. Both are now left off the tool list, and with `escalate` gone
  the role text, the loop-recovery reminders and the repeated-prompt check no
  longer point to it (ADR-0113). Interactive sessions keep `escalate`: they ask
  before handing off.
- **Memory across sessions** (ADR-0111): `get_memory` now also searches the
  project's earlier sessions (hits labelled `other session`), and when the
  user explicitly asks to remember or keep track of something, `record_memory`
  calls of that turn are filed as `producer: user` whatever the model passed,
  so the fact reaches global memory. Before, a backlog recorded as the
  model's own inference stayed session-scoped and a new session answered "no
  relevant memories found" (2 of 3 runs of a long-session benchmark).

- **Turn boundaries no longer miss the prompt cache.** milk rebuilt each
  turn's history differently from what it had sent: user messages lost their
  `<milk-context>` block and gained a `[user to …]` label, assistant messages
  lost their `reasoning_content`, and the window of expanded tool trails slid
  by one turn on every tool-using turn. A provider that caches only requests
  extending an earlier one (MiMo, measured) then re-read the whole history at
  full price on every turn. The agent's own turns are now replayed exactly as
  sent (`Turn.Sent`, `TrailStep.Reasoning`, `Turn.SentReasoning`), trail
  capture caps sit above the live limits, and old trails are compacted by
  hysteresis (expand until 160 KB, collapse to 64 KB) instead of every turn
  (ADR-0112). Session files grow by the stored reasoning; `--no-reasoning`
  exports strip it.
- **An omitted `tool_search` now means `auto`, as documented.** The run loop
  only applied deferred-tool handling when the value was literally `"auto"`, so
  an agent that left the key out — the documented default since #480 — silently
  ran `off`. With the engagement threshold, sessions with built-in tools only
  are unchanged (the estimate stays below `tool_search_min_savings`); sessions
  with a large MCP set now defer their tools without having to set
  `"tool_search": "auto"` explicitly. `"off"` still disables it.
- **A slow-DNS endpoint is no longer "agent not available".** The HTTP
  availability probes cancelled themselves at the 3s fast bound, so the 7s grace
  window for slow links never applied: a host whose DNS lookup alone takes
  longer than 3s (e.g. a dead first nameserver in `resolv.conf`) read as down at
  TUI startup and on every per-turn re-check, for primary and escalation alike.

### Changed

- **Release workflow marks tags containing `-` (e.g. `v1.2.0-rc1`) as
  pre-releases**, so a release candidate is not offered as the latest release.

## [1.1.0] "Snow White" — 2026-12-06

Everything merged since `v1.0.0` (2026-11-29).

### Upgrade notes (1.0.0 → 1.1.0)

- **The files panel answers to `/panel files`** — the title it has always
  rendered. `/panel project` stays a working alias and pre-rename panel-state
  files keep restoring.
- **New opt-in**: `cache_warming: "auto"` on the Bedrock native path (requires
  `prompt_caching: true`). The default stays `off`.
- **New install channel**: `pip install milkai` ships the release binary per
  platform (the npm channel follows separately).
- **Workspace**: the files/git panels can open a second root beside the
  session cwd (`/root add <path>`, ADR-0110) — pure addition; single-root
  rendering is unchanged.

### Changed

- **`/panel files` is the canonical name of the files panel** — the panel has
  rendered the title "files" since it shipped while the command stayed
  `/panel project` (the region's birth name). The command, tab completion,
  `/keys`, toasts and the panel tip now say `files`; `project` stays accepted
  as a legacy alias everywhere, and pre-rename panel-state files keep
  restoring (their `"project"` key is mapped on load).

### Added

- **`cache_affinity: "session"`** (issue #509): stamps `prompt_cache_key`
  with the session ID on the OpenAI-compatible request paths (chat
  completions + Responses, and the cache re-prime replays), opting the
  session into provider-side prompt caching where the field is honored
  (OpenAI, Mistral, compatible gateways). Default `off` keeps requests
  byte-for-byte; Bedrock/claude-cli are documented no-ops. `providers.md`
  gains a "Cost levers" section covering the account-side levers (plan
  allowances covering third-party harnesses, endpoint-class billing, Batch
  APIs) next to milk's request-side ones.
- **Multi-root files and git panels** (issue #501): `/root add <path>`,
  `/root remove <path|#n>` and `/root list` open a second workspace root next
  to the session cwd — the two render **side by side as columns in a
  doubled-width panel**, with a static `/root add` hint at the bottom of the
  file tree while another root fits. Row ids and expansion state are
  root-qualified (`r1:src/main.go`) so two roots can hold the same path;
  clicks resolve against the cell's owning root (previews, diffs, git
  commands), the keyboard cursor walks the grid cells with ↑↓, and the
  triple-click @-mention emits a path the input resolves (cwd-relative when
  inside the cwd, absolute otherwise). The wheel scrolls panels *weighted*
  like the transcript (spring-glided). Roots persist folder-bound in the
  panel-state file behind the same `remember_panel_state` gate; single-root
  rendering stays byte-identical to before (ADR-0110).
- **`pip install milkai` — the PyPI distribution channel**: one wheel per
  release platform ships the official release binary (no install-time
  download), built from `packaging/pypi/` with build-time checksum
  verification; the npm installer ships alongside in `packaging/npm/`.
- **`cache_warming: "auto"` now works on the Bedrock native path** (with
  `prompt_caching: true`). The idle replay is a non-streaming Converse call
  with `maxTokens: 1`, built by the same request builder as the real turn so
  it refreshes exactly the `cachePoint` prefixes the next turn reads. The
  chain stops early when a replay shows no cache activity (prefix not
  cacheable) or is stopped by a content filter. `cache_warming: "auto"` on
  Bedrock without `prompt_caching` warns at config validation instead of
  silently doing nothing. Default stays `off`.
- **Memory injection telemetry**: `milk.memory.percepts_injected` and
  `milk.memory.percept_inject_bytes` counters record what each turn's
  relevance-gated injection delivered — the per-turn prompt cost of the
  memory feature, which previously existed on no stream (recall and
  consolidation were already instrumented; the channel that ships facts into
  every request was not).
- **Showcase recording tooling**: `sleep_ms` pause steps (recordable
  deliberate gaps between keystrokes), manifest key validation against the
  tape vocabulary (with `BTab`→`Shift+Tab` transcription), a fix for mp4
  recording output (the derive pass no longer rewrites its own input), and
  the new `demo/showcase-workspace.yaml` two-root workspace demo.

### Fixed

- **Transcript colorize raw tails**: two transient render paths (the post-turn
  fast suffix and the open-block clip) appended text without the colorizer —
  a reply could show literal `**bold**`/raw markdown until a resize. Both now
  colorize exactly like the full pass.
- **Bedrock native usage accounting**: ConverseStream delivers the metadata
  frame (usage + cache metrics) *after* `messageStop`, and the stream reader
  stopped at `messageStop` — every Bedrock-native turn recorded zero tokens.
  The stream now drains to EOF.
- **SigV4 credential-refresh retry resent an empty body**: the retry shared
  the first attempt's drained request body (with its original
  Content-Length), breaking every `aws_refresh_cmd` bootstrap behind an
  opaque HTTP error. The body is now buffered once and re-sent per attempt.
- **Files/git grid separator**: an over-wide repo-header row pushed the grid's
  `│` gutter because row fitting only padded. Row fitting clamps before
  padding, and git root headings budget by display width.

## [1.0.0] "Milky Way" — 2026-11-29

Everything merged since `v0.10.3` (2026-11-24) — the first stable release.

### Upgrade notes (0.10.3 → 1.0.0)

- **Two new defaults, both measured and both escapable:**
  - `prompt_layout` now defaults to `stable`: per-turn dynamic context (project
    orientation, percepts, current goal) rides the new user message instead of
    the system prompt and leading history — a cache-friendly layout (A/B:
    quality parity, −41% cost). Opt out per agent: `prompt_layout: "classic"`.
  - `tool_search` now defaults to `auto`: non-pinned tool schemas are deferred
    behind the `tool_search` tool, served as one-line stubs until searched
    (measured across a capable cloud model and two local small models: quality
    parity, slimmer wire). Opt out per agent: `tool_search: "off"`; tune the
    pin set with `tool_search_pin` and `tool_search_stub_cap`.
- **Project overlays deep-merge now** (`JSON Merge Patch`, RFC 7386, with
  `agents`/`mcp_servers` merged by name): a partial agent entry in
  `<project>/.milk/config.json` inherits every field it omits instead of
  resetting them to defaults — the root of the `/agent add`-then-`/agent
  switch` bug class. An explicit `null` still clears a field.
- **Config and session files are forward-compatible**: keys the running
  version does not recognize are preserved on save (deletions of *known* keys
  still persist) — editing a newer milk's config with an older milk no longer
  silently deletes the new settings. See
  [operations.md](docs/guides/operations.md#live-configuration-reload).
- **`milk version` exists.** Previously there was no `version` subcommand and
  `milk version` was parsed as a prompt, sending `version` to your provider.
- `/usage`'s cumulative table no longer double-counts the current session —
  `milk.tokens.*` metrics carry a `session_id` and the reader subtracts this
  session's flushed contribution before adding the exact session-store total.
  Totals may therefore differ from 0.10.3's inflated numbers.
- `result.route_history[]` gains an additive `reason` field in
  `--output-format stream-json` (per-hop routing rationale, same vocabulary as
  `system/init`).
- Eval reports label score ties as ties (cost tie-break), print per-turn
  routing/model/payload lines, and mark unjudged cells as missing data — never
  a silent `0`.
- Startup availability probing tolerates slow DNS with one bounded grace
  window instead of refusing to start (`neither primary nor escalation agent
  is available` false negatives on 5s+ lookups).
- TUI: a zero-length click no longer enters transcript selection mode
  (ctrl+arrows stay with the input), and fold-header clicks toggle the right
  block when reflow glues two headers onto one row.

### Added

- **`tool_search`: deferred tool schemas with on-demand loading** (issue #480)
  — pinned tools stay fully on the wire, everything else becomes a one-line
  stub plus the `tool_search` search tool; pi-grade BM25 ranking, guess-safe
  policy (read-only guessed calls execute, mutating ones refuse and teach the
  schema inline), batch-safe corrective results, loaded-set persistence across
  turns, and a design record (`docs/internal/design/tool-search-design.md`).
- **Payload diet** (issue #462) — config-gated `tool_description_tier:
  full|compact|lean` plus a first-request payload meter (`result.payload` /
  `Payload [...]` report lines); measured −37% tokens at quality parity.
- **`system_prompt_tier: lean`** — restraint-preserving system-prompt diet
  (behavioral core and role directives kept, protocol prose dropped; −39% at
  the framing/rules region) with an anti-creep size budget test.
- **Cache-friendly `prompt_layout: stable`** with the dynamic context block,
  plus an idle prompt-cache re-prime (`cache_warming: off|auto`, bounded at
  30 min idle) and a wire-level replay-prefix test.
- **Multi-session observability hardening** (issues #455–#458) —
  `service.instance.id` + PID attribution, cross-session metric aggregation,
  same-day-safe trim archives with locking, rotation sized off the shared
  file, size caps re-checked at turn boundaries, and a runtime `/otel off|on`
  gate; `session_id` now also stamps turn-path `milk.log` WARN lines.
- **Eval: pi adapter** (`pi --mode json` batch runner), **route/model
  attribution** in results, and three new tooling scenarios with fixture
  discrimination tests: `tooling-debug-and-extend`, `tooling-plan-and-iterate`,
  `tooling-parallel-sprint`.
- **`milk version`** subcommand (see upgrade notes).
- `result.route_history[].reason` on the stream-json wire (ADR-0049-additive).

### Fixed

- **Router/classifier**: the fallback reason no longer collapses to an
  ambiguous `default` (`classifier: primary` vs `classifier error — defaulted
  local`), and single-file mechanical refactors are pinned as primary in the
  classifier prompt.
- **Completion-claim discipline**: prompts now require a fresh tool call
  backing every completion claim, scope-matched to the claim ("no remaining
  occurrences" needs a case-insensitive whole-file/worktree search) — closes
  the false-verification defect (issue #469).
- **`/agent` commands re-read the merged config**, not the global file —
  `/agent add` followed by `/agent switch` sees overlay-created agents again
  (issue #475 class).
- **Slow DNS no longer blocks startup** — availability probes get one bounded
  grace window (issue #476); blackholed hosts still fail fast.
- **Eval harness**: judge evidence renders deletions (`**DELETED: path**`),
  `results.json` is backed up (timestamped) before an overwrite, unjudged
  cells are explicit missing data with a coverage line and a winner guardrail
  (issues #479, #487), and the isolation matrix works when the checkout lives
  under `/tmp` (issue #463).
- **`/usage` cumulative tokens de-duplicated** via session-labeled counters
  (issue #459).
- **TUI**: fold-header clicks toggle the correct block when headers glue onto
  one render row (column-aware hit-testing, render-order ordinals); a
  zero-length click doesn't latch transcript selection mode.
- **tool_search iteration fixes** (from measured failures): corrective
  guidance results don't cancel batch siblings (ADR-0062 exception), refused
  deferred-mutating calls echo the schema and mark the tool loaded
  (teach-inline), the loaded set survives turns via history seeding, and
  held calls never count as duplicate-loop/doom-loop evidence.
- **Colorize**: run-aware `**`/`*` emphasis (issue #453).

### Changed / Docs / Tests

- Docs: the tool_search design record (v1.1 with post-critique amendments and
  the Phase-3 provider verification matrix), lean-prompt and tool-search
  provider guidance, operations notes (concurrent sessions, config merge
  semantics, forward compatibility), ADR-0062's soft-outcome exception, and
  the eval reference (tie labels, routing/payload lines, judge cell policy).
- Tests: fixture discrimination tests for all three new eval scenarios, the
  pin-drift guard, prompt size budgets, batch/refusal/teach-inline matrix,
  wire-e2e for byte-stable tools arrays, and the selection-mode regression
  matrix.

[Unreleased]: https://github.com/scoutme/milk/compare/v1.1.5...HEAD
[1.1.5]: https://github.com/scoutme/milk/compare/v1.1.4...v1.1.5
[1.1.4]: https://github.com/scoutme/milk/compare/v1.1.3...v1.1.4
[1.1.3]: https://github.com/scoutme/milk/compare/v1.1.2...v1.1.3
[1.0.0]: https://github.com/scoutme/milk/compare/v0.10.3...v1.0.0
