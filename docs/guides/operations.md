# Operations

Running milk day to day: memory, observability, loop detection, task tracking, config reload, and graceful degradation.

---

## Memory

milk keeps a **Percept store** — small remembered facts that survive across sessions, separate from conversation history. Percepts are **re-affirmed** when re-stated (a repeated fact gains one corroboration per run — repetition within a run adds nothing), **decay** with milk running time when not (NREM consolidation runs after every turn — any host and any role: TUI and ACP, primary and escalation, workflow steps and background jobs — and at exit: decay → edges → durability → prune → archive → promote), and graduate to the global store when strong, corroborated *and* durable. The full weight model is below ([Memory weight model](#memory-weight-model)) and in [ADR-0091](../adr/0091-memory-consolidation-v4.md).

### Commands

| Command | Action |
|---|---|
| `/learn <statement>` | Explicitly remember a fact |
| `/memory [global\|session\|<pattern>]` | List percepts, optionally scoped or filtered |
| `/memory show <pattern or #id>` | Show full detail for matching percepts |
| `/forget <pattern or #id>` | Delete matching percepts |
| `/panel memory` | Toggle the right-side memory panel (closed by default; opens when memory content is present) |

The `#id` form accepts a short hex prefix (4–64 chars); the `#` is optional.

### Memory tools

Agents backed by an inference server (HTTP or Bedrock) get four memory tools with no configuration — the same store the slash commands above operate on (issue #172):

| Tool | Parameters | Returns |
|---|---|---|
| `record_memory` | `content`, optional `subject`, `producer`, `consumer`, `relation`, `related_to` | new percept ID — or a "reinforced existing percept" note (near-duplicates strengthen instead of duplicating); `relation`/`related_to` link the fact to an existing percept (see below) |
| `get_memory` | `query`, optional `min_confidence`, `max_results` | relevant percepts, best-first — global, this session and earlier sessions of the same project (those hits are tagged `other session`) |
| `list_memory` | optional `scope`, `producer`, `consumer`, `min_w`, `pattern` | percept table |
| `forget_memory` | `id` and/or `ids` and/or `pattern` | deleted percepts — or an error |

- **Who has them**: live primary and escalation turns, workflow roles, agent-as-tool peers (`agent_<name>` calls), and background subagents (`spawn_background_agent`) — the last two inherit their invoker's memory visibility. `claude-cli` and subprocess agents (aider, smolagents) don't use milk's tool loop and keep their existing write-path tags instead.
- **What belongs in a percept**: durable knowledge — user preferences and decisions, project constraints, environment facts — that a future session must have and cannot re-derive from the transcript, the code, or issue trackers. **Not** transient information: task progress, run results, issue/PR status, "done/fixed/merged" milestones. Task state goes to `update_task`/`complete_task`; outcomes live in their artifacts. The tool description and the system-prompt mandate both state this boundary (it exists because audit found agents recording run logs and filing milestones as percepts).
- **`forget_memory` matching is the `/forget` contract**: `id`/`ids` accept a percept ID (leading `#` optional), an ID prefix, or a description that must match exactly one percept (several matches are ambiguous — an error listing them); `pattern` deletes every percept whose content contains the substring (the batch path). All targets resolve before anything is deleted — an unresolvable or ambiguous target returns an error-shaped result and the store is left untouched. Every lookup spans **all live session files**: a percept sitting in another session's file is matchable and forgettable from here (previously only resuming that session, or editing its file by hand, could reach it), and the all-or-nothing guarantee counts ambiguity across the whole store.
- **`producer: user` is what survives into the next session.** A percept the agent records as its own inference starts session-scoped; one filed as `user` graduates to global memory. When your prompt explicitly asks to remember or keep track of something ("remember…", "keep these notes in mind", "don't forget…", "from now on…"), every `record_memory` call of that turn is filed as `user` regardless of what the model passed (ADR-0111).
- **Visibility is role-derived**: `get_memory`/`list_memory` see the calling agent's own consumer tag plus shared percepts — an escalation-role call also sees `consumer: "escalation"` percepts (it used to be hardcoded to the primary view). `list_memory`'s `consumer` argument narrows to a named tag explicitly.
- **Limits apply**: `limits.included_tools`/`limits.excluded_tools` scope the memory tools like any other built-in. The system prompt's memory-tool mandate is only injected when the tools actually survived that filtering — a model is never told to call a tool it doesn't have.

### Memory weight model

Every Percept carries a confidence weight `w` in `[0,1]`, derived from persisted primitives (ADR-0091): a provenance `prior` (who asserted it), an `evidence` count of corroborations, a `contradictions` count of conflicts, a `superseded` flag, and a `use_count`. Six forces move them. "Consolidation" below runs after every turn on every path — TUI, ACP, primary and escalation alike, plus workflow steps and background-agent runs (unified so no turn path skips it, issue #375) — when milk exits, and after a single-prompt run — and it counts *milk running time* (summed over sessions, like the staleness clock), never turns or sessions, so a chatty session forgets no faster than a quiet one:

1. **Birth** — the prior is who asserted it: `user` facts start at 0.9, inference (`primary`/`escalation`) at 0.7, system hints at 0.4, `core` (`/learn`) at 1.0.
2. **Reinforcement (re-confirmation)** — re-stating a near-duplicate fact (Jaccard token overlap ≥ 0.60, or containment ≥ 0.65 when both sides hold ≥ 20 tokens — issue #375) re-affirms the existing percept instead of inserting a copy: `updated_at` touched, `use_count += 1`, `w` refreshed to its derived strength `prior + 0.25·evidence/(evidence+2)` (capped at 0.90 — corroboration never mints perfect confidence). Corroboration counts at most once per run (`evidence += 1`); repetition *within* a run is echo and adds nothing, so no single sitting can mint a trusted fact. The corroboration term saturates — the second confirmation counts far more than the tenth.
3. **Running-time decay** — non-core session percepts decay with a 3-running-day half-life (`w *= 2^(−Δt/3d)`, pruned at `w ≤ 0.20`); global ones sink toward the prune floor with a 60-running-day half-life. Δt runs from the last re-confirmation, so a fact restated yesterday decays like a fact restated yesterday, not like its birthday. The half-life grows with `use_count` (a fact that keeps being recalled or injected forgets up to 2× slower — repetition buys persistence, never truth) and halves while the percept is superseded. `core` never decays.
4. **Typed edges** (below) — positive edges add one corroboration event (at most once per run) to the `extends`/`derives` target or the `updates` source (the newer claim); `contradicts` adds one conflict event to both endpoints (`w −= 0.10` per distinct run, saturating at −0.30). Each event moves `w` by exactly its marginal derived delta, so re-running consolidation over the same edges changes nothing.
5. **Promotion — strength, corroboration, durability.** `core` and `user` facts graduate to the global store at derived strength ≥ 0.80 (explicit assertions take the fast path). Everything else needs derived strength ≥ 0.80 **and** `evidence ≥ 2` — corroborated in at least two distinct runs — **and** durability: the strength has sat at/above 0.80 for `promote_stable_days` (default 1) of running time without a contradicting or superseding event. A boost burst cannot graduate on momentum. A live `contradicts` edge or an `updates` supersession blocks until resolved (`/forget` of one side). Held-back candidates are counted in the `promotion_deferred` metric. The threshold check reads the *derived* strength (forgetting is not falsifying); visibility (`min_confidence`) and pruning still read raw `w`.
6. **Rank score (ordering only)** — recall, eviction and the injection budget order by `rank = w · (1 + r) · (1 + e)` with `r = 0.10 × 0.5^(age/30d)` (since `updated_at`) and `e = 0.05 · min(evidence, 4)`. Age or corroboration never hide or mint a fact at a gate.

**Stale global percepts are archived** (ADR-0056). A global percept is stale when it has decayed to `prune_threshold` *and* has gone unused for `global_archive_after_days` (default 14) of milk running time. The clock counts the time milk is running, summed over sessions — one 20-day session counts like ten 2-day ones — and is independent of how often consolidation runs. *Used* means re-stated, returned by `get_memory`, or injected into a prompt; any use restarts the clock. Stale percepts are **moved**, not deleted, to `~/.milk/memory/global-archive.jsonl` (one JSON line each, with when and why, plus the edges touching them). Percepts that existed before this feature start their clock at zero, so nothing is archived right after an upgrade. Set `global_archive_after_days` negative to disable. Session files self-clean the same way (issue #375): an empty session file left behind by a finished session is removed the next time the store opens — only files that provably hold nothing, never a live or currently open session — so `~/.milk/memory/` stays proportional to the content that actually exists.

- `/memory stale` — global percepts by idle time and what is due for archiving.
- `/memory archive` — list the archived ones.
- `/memory restore <id>` — bring one back (its clock restarts).

**Edges** (wired via `record_memory`'s `relation` + `related_to`): `extends`/`derives` corroborate the target, `updates` corroborates the source (the newly recorded claim) and supersedes the target — a superseded percept forgets faster (half-life halved) and cannot promote while the edge is live — and `contradicts` marks a conflict (both endpoints lose 0.10 of weight per distinct run). The producer agent decides semantics — milk never fabricates relations. Edges are stored with the "from" percept's store file and apply to endpoints in that same file. `related_to` resolves across live session files like forget does, so a target may live in another session's file: the edge keeps full provenance and its file-local rule is unchanged — the from-side's own events fire, the foreign endpoint receives none, its file never being loaded here.

All knobs are prepopulated in the generated config's `memory` block (`session_half_life_days`, `global_half_life_days`, `reconfirm_cap`, `promote_threshold`, `promote_stable_days`, `prune_threshold`, `recency_boost`, `recency_half_life_days`, `global_archive_after_days`); zero/missing fields fall back to the defaults above. (`reconfirm_boost` is gone as of ADR-0091 — the saturating corroboration term replaces it; the old key is ignored.) OTel: `milk.memory.consolidation.*` counters (including `global_decayed` and `promotion_deferred`), `milk.memory.percept_events{event=reinforce}`, and `milk.memory.global_archived`. Per-turn injection — what the relevance-gated recall actually shipped into the request (`percepts_injected` count, `percept_inject_bytes` content bytes, both metric-only, summed over the run) — is the memory feature's prompt cost: divide by the turn count to get the per-turn average.

### Tuning

The knobs that control injection limits, re-injection cadence, and per-agent overrides live in [docs/guides/providers.md — Memory configuration](providers.md#memory-configuration) and [Context budget configuration](providers.md#context-budget-configuration), since they're usually set per-agent alongside the rest of that agent's config.

### Moving state between machines

`milk state export` / `milk state import` pack and merge the memory and session stores as one portable bundle ([ADR-0117](../adr/0117-state-bundles.md)):

```
milk state export backup.tar.gz             # memory + sessions (config excluded)
milk state export backup.tar.gz --include-config   # also carry config.json (API keys!)
milk state import backup.tar.gz --dry-run   # preview the merge plan
milk state import backup.tar.gz             # merge into this machine
milk state import backup.tar.gz --remap-cwd /home/a=/home/b   # fix cross-machine session paths
```

The bundle is a gzip tar mirroring the state-root layout under a versioned `manifest.json` (SHA-256 per member, verified on import). Import **merges, never clobbers**: sessions are copied by UUID (existing ids are skipped unless `--force`), percepts merge by ID (with `--force`, an incoming copy wins only when strictly newer), the global archive is appended deduplicated, and `sessions/index.json` is regenerated from the sessions' `cwd` fields rather than copied. `config.json` is excluded by default in both directions because it can hold API keys. Session-ID remapping and live sync are out of scope — tier 2 of #599 will reuse this format as its wire shape. Both commands accept `--json` for machine-readable output.

---

## Observability

milk exports OpenTelemetry-shaped signals to JSONL files under `~/.milk/otel/` — no external backend required.

Config mutations are part of that record ([#404](https://github.com/scoutme/milk/issues/404), [ADR-0101](../adr/0101-config-write-safety.md)): every config save, bookkeeping patch and refused write emits a `config_write` / `config_write_refused` event (kind, path, byte count) — a future config incident is attributable from the log instead of lost to overwritten mtimes. The write itself is atomic and lock-serialized, and `config.json.bak` always holds the content the *previous* save replaced.

| Command | Action |
|---|---|
| `/metrics` | Latest value for each metric+label combination (aggregated across concurrent sessions — see below) |
| `/otel` | File sizes, record counts, timestamp bounds, emission-gate state |
| `/otel off` / `/otel on` | Close/reopen this session's emission gate immediately — every signal write and `milk.log` line is discarded while closed, no restart needed (`/otel on` says so if OTel never started this session) |
| `/otel trim` | Archive current files, recreate empty ones, keep only the 3 newest archives per file (old archives are pruned at startup too); same-day re-trims claim a fresh time-suffixed archive name instead of overwriting the first one, and a size-cap auto-disable is lifted |
| `search_signals` (tool) | Case-insensitive search over the raw JSONL |
| `/usage` | Token usage report — cumulative, this session, since start — broken down by agent role and model, with a `tok/s` throughput column |

### Concurrent sessions

Several milk sessions (TUI, `milk serve --acp`, background jobs) can share one config root and therefore the same `~/.milk/otel/` files. The observability layer is built for that:

- **Attribution.** Every exported record's `Resource` carries `service.instance.id` (`<pid>-<nonce>`) and `process.pid`; every `milk.log` line carries `pid=`; spans started under a turn's context (TUI and ACP both stamp it) carry `session_id`. Filter on those to separate writers — plain `slog` WARN lines emitted outside a turn only carry `pid` (session tagging for those is tracked in the escalation/context plan doc).
- **Readouts.** `/metrics` resolves the latest datapoint *per writer instance* and then aggregates: cumulative counters are summed across instances (each process's counter covers its own lifetime → the sum is the true total since the last trim), gauges/last-value instruments take the newest datapoint (sessions observe the same file/store — summing would multiply it). `/usage`'s cumulative table sums `milk.tokens.*` across instances the same way, then subtracts the *current* session's own flushed datapoints before adding its session-store totals — `milk.tokens.*` counters carry a `session_id` label (#459 option C), so a token counts exactly once while the unflushed tail (≤ one `metrics_flush_minutes` interval) still appears; `/metrics` consequently renders `milk.tokens.*` as one line per session label (each summed across instances), and data written before #459 (unlabeled) keeps the historical additive behavior. Both were previously last-writer-wins: a second session's flush silently replaced the first's numbers (#455, #456).
- **Sizing.** `otel.max_mb` is re-checked at turn boundaries (stat-only, throttled to once a minute) instead of only at startup; exceeding it closes the emission gate with one last `otel.disabled_file_cap` record in `milk.log`, `/otel` shows the state, and `/otel trim` reopens the gate (#457).
- **Trim/rotation.** `/otel trim` claims its archive name atomically (`<file>.<date>.jsonl`, then `<file>.<date>.<HHMMSS>.jsonl` and numbered variants), streams the copy before truncating in place (open append descriptors keep working — trim never renames the live file), and serializes against `milk.log`/debug-log rotation on a `<file>.lock` sidecar. Rotation is sized off the *shared* file's stat size, so N sessions rotate once at the cap instead of each racing its own byte count (#457).

### Throughput (tok/s)

milk measures generation throughput per completion request and aggregates it per turn and per (model, role):

- **Decode tok/s** — output tokens ÷ the generation window (first streamed output token → last). Tool execution and other between-request time is excluded, so a slow tool call never dilutes the rate.
- **TTFT** — request send → first output token (queue + prefill).

Sources: local/Bedrock/Responses providers are timed directly from the SSE stream; claude-cli turns use Claude Code's own `duration_api_ms` / `ttft_ms` from the result event; generic subprocess agents (aider, smolagents) report no timing and show `—` rather than a fabricated number.

Where it shows: the TUI status bar (live `tok/s` estimate while streaming; `(last:↑…↓… · 42 tok/s · ttft 0.8s)` when idle), the `/usage` table's `tok/s` column, and the stream-json result event's `output_tokens_per_second` / `ttft_ms` fields. OTel counters/histograms: `milk.tokens.decode_seconds` (summed, the /usage denominator), `milk.tokens.ttft_ms`, `milk.tokens.decode_ms`.

### Config

```json
{
  "otel": {
    "enabled": true,
    "log_level": "DEBUG",
    "log_context": true,
    "traces": true,
    "metrics": true,
    "warn_mb": 50,
    "max_mb": 256,
    "metrics_flush_minutes": 5
  }
}
```

`otel.log_context: true` logs the full content of every request payload at DEBUG level to `~/.milk/otel/logs.jsonl` (requires `log_level: "DEBUG"`) — covers the claude-cli static/dynamic context files and prompt, the full local/Bedrock inference request body, and subprocess agents' context/prompt temp files.

### Reading memory metrics

Memory counters are OTel **cumulative** counters with per-process semantics — read them with these rules or you will draw wrong conclusions (issue #375 was filed on exactly such a misreading):

- **Never sum raw data-point values.** Each exported point repeats the running total; summing a series of them produces a number that means nothing (this is how "1537 consolidate increments" was counted when the true figure was ~135 — the sum of cumulative values, not increments).
- **Never read a single point as a rate.** The last point of `percept_events{event=consolidate}` is just how many passes *that process* ran; `4` in an idle session is a complete lifetime total, not a stall.
- **Differences within one process are real increments.** Each milk process restarts its counters at 0 (value drops in the file = process restart); delta a series only between points of the same process.
- **The logs are the complete record.** `consolidation_run` lines in `logs.jsonl` are emitted and batch-flushed within ~1s, while metric points land only on `metrics_flush_minutes` (default 5) and at session end — a hard kill (SIGKILL) can lose up to one flush interval of metric points, never of logs. Parity between the two is enforced by a test (`TestObsParity_MemoryEvents`).

| Instrument | Kind | Log counterpart |
|---|---|---|
| `percept_events{event=record,recall,consolidate,reinforce}` | counter | `percept_recorded` / `percept_recalled` / `consolidation_run` — **reinforce is metric-only** |
| `percepts_recorded` / `percepts_recalled` | counter (by producer/scope) | as above |
| `consolidation.decayed/pruned/promoted/promotion_deferred/global_decayed` | counter | sums of the `consolidation_run` attributes of the same name |
| `global_size` | gauge | `consolidation_run.global_total` |
| `global_archived` | counter | archive file lines (metric-only otherwise) |
| `session.duration_ms` | gauge | — |

Until the parity checklist in issue #378 is fully closed, treat dashboards on these numbers as verification aids, not tuning inputs — the store state and the `consolidation_run` log already prove cadence.

### Colored structured log (`log_format: "pretty"`)

`milk.log` is written as `text` by default. `"log_format": "pretty"` writes the same records through Charm's `log` handler: colored level, timestamp, message and `key=value` attributes. Colors are forced into the file, so read it with `tail -f` or `less -R`. `milk otel debug enable` switches a plain format to `pretty` and `milk otel debug disable` restores the previous one (an explicit `pretty`, `json` or `off` is respected; the change applies from the next start).

Every answer from an agent logs one `agent response` line at INFO, so it shows without debug: `agent`, `model`, `role`, `input`, `output`, `cache_read`/`cache_write`, `ttft_ms`, `tok_s` and `cost_usd`. Values the provider did not report are left out, never written as 0.

### Raw debug logs

Separate from OTel, three flags capture raw protocol traffic verbatim:

| Field | Default | Writes to |
|---|---|---|
| `debug_claude_code` | `false` | `~/.milk/claude_debug.ndjson` — every raw NDJSON line from the Claude CLI subprocess |
| `debug_local` | `false` | `~/.milk/local_debug.log` — every raw SSE line from the local/Bedrock agent's HTTP stream, including unparsed/blank lines |
| `debug_subprocess` | `false` | `~/.milk/subprocess_debug.log` — every raw stdout line from subprocess agents (aider, smolagents) |

`milk otel debug enable` turns all of the above on in one command (and prints the paths); `milk otel debug disable` reverts them.

---

## Loop detection

milk monitors agent output for signs of looping — repeating the same phrase, tool call, or response pattern — to prevent runaway token consumption when nobody notices and interrupts manually. Four complementary systems work together:

### Agent-internal detectors (`internal/agent/local/`)

Operate inside the local agent's tool iteration loop. All share the same recovery flow: crop looping messages from context, inject an escalating recovery nudge (mild → strong), then terminate after max attempts.

| Detector | File | Catches | How |
|---|---|---|---|
| **Streak tracker** | `loop_streak.go` | Same reasoning hash or tool-call signature across consecutive iterations | SHA-256 of normalised reasoning (truncated to 500 chars, leading phrases stripped) |
| **Streaming n-gram** | `reasoning_ngram.go` | Periodic reasoning repetition during streaming ("I'm done → let me check → I'm done") | Sliding 500-token window, detects blocks of 4+ tokens repeating 10+ times consecutively. **Cuts the stream immediately** to save tokens. |
| **Text-loop tracker** | `loop_streak.go` | Same output text across consecutive steps | Normalised text (200 chars, leading phrases stripped) compared across steps |
| **Duplicate tool calls** | `local.go` | Model re-issues a tool call already executed with identical arguments while *nothing changed in between* | Exact match on tool name + arguments. Read-only tools (reads, searches, `bash_output`, `web_fetch`, status readers) never count in a mixed batch; a pure read-only batch is only flagged after `readOnlyRepeatLimit` (3) identical executions. Any file write **or `bash` call** resets the memory (`resetExecutedKeysAfterStateChange`) — state changes made through `bash` (`git checkout`, `gh pr merge`, …) used to make legitimate re-check batches look like loops. Nudges first (similarly to MiMo-Code's approach); terminates after max recovery. |
| **Doom-loop gate** | `local.go`, `loop_streak.go` | 3 *consecutive* iterations issuing the exact same tool-call batch (stronger signal than "duplicate tool calls" above, which fires on any repeat seen anywhere earlier in the turn) | Not a nudge — raises an interactive permission ask before letting the model continue, or fails closed immediately for a background job/workflow step (no one to ask) |

### TUI-level detector (`internal/loop/detector.go`)

Operates at the streaming/TUI layer. Catches patterns the agent-internal trackers can't see:

| Signal | Scope | Catches | Default threshold |
|---|---|---|---|
| `chunk_repetition` | Intra-turn | Same text repeating consecutively in streaming output | 5 occurrences / 50-chunk window |
| `chunk_repetition` (scattered) | Intra-turn | The same chunk recurring within the window without needing to be back-to-back | Chunks ≥ 40 runes only, to avoid flagging short boilerplate phrases |
| `reasoning_chunk_flood` | Intra-turn | Too many reasoning chunks with no content output or tool call since the last progress | 5000 chunks |
| `token_velocity` | Cross-turn | Rapid token consumption without progress | 300k tokens / 60s |
| `silent_burn` | Per-turn | High input tokens, near-zero output | 20k input tokens |
| `turn_flood` | Session | Excessive turns without user input | 10 consecutive non-user turns |

Note: consecutive reasoning chunk repetition (`SignalReasoningChunkRepetition`) was removed from the TUI detector — it is now handled more effectively by the streaming n-gram detector, which cuts the stream immediately instead of just warning.

### Try-best detector (`internal/loop/try_best.go`)

Operates at the tool-execution layer. Catches the most common real-world loops:

| Signal | Catches | Default threshold |
|---|---|---|
| `edit_repeat` | Near-identical edits to the same file (Jaccard similarity on normalized diffs) | 0.8 similarity × 2 prior matches in window of 12 |
| `bash_retry` | Same failing bash command retried without success | 3 consecutive failures |
| `action_streak` | Non-progressing actions of the same kind (edit or verify) | 4 consecutive failures |

**Intra-turn** (the primary case): every streaming chunk passes through a ring buffer of the last 50 chunks, checked two ways — consecutive identical chunks, and (for longer chunks only) the same chunk recurring anywhere in the window without needing adjacency. Either one auto-interrupts the turn. **Cross-turn**: after each turn, token velocity, silent burn, and turn count are checked. **Tool-level**: after each tool call, edit similarity, bash retries, and action streaks are checked.

Transcript messages split two categories: `[⚠ loop detected: …]` for genuine repetition-based loop evidence (chunk/n-gram repetition, streaks, duplicate tool calls, doom loop) and `[⚠ consumption: …]` for consumption/volume threshold crossings (`reasoning_chunk_flood`, `token_velocity`, `silent_burn`, `turn_flood`) — a counter crossing a threshold is a burn-rate warning, not evidence of a loop. `reasoning_chunk_flood` counts reasoning chunks *since the last observable progress*: content output or a committed tool call resets the accumulation, so a tool-heavy turn that keeps producing never builds toward its limit — only an unbroken thinking burst with no output and no tool call does. No numeric confidence percentage is shown anywhere: the internal severity score is a fixed per-signal constant, not a measured probability (`token_velocity`, the one signal with a computed heuristic, carries a qualitative `severity:` word instead). The status bar shows `[⚠ <category> — auto-interrupted]` when a signal auto-interrupts the turn, or `[⚠ <category>: <message>]` for warn-only signals. A user turn resets all warnings and the turn-flood counter. Works identically across every provider — the intra-turn monitor sits at the TUI layer, not inside any specific agent driver.

```json
{
  "loop_detection": {
    "enabled": true,
    "chunk_repetition_threshold": 5,
    "chunk_window_size": 50,
    "chunk_repetition_min_scattered_length": 40,
    "reasoning_chunk_flood_threshold": 5000,
    "token_velocity_window_seconds": 60,
    "token_velocity_threshold": 300000,
    "max_silent_burn_tokens": 20000,
    "max_consecutive_turns_without_user": 10,
    "auto_interrupt": false
  }
}
```

Default: detection on, `auto_interrupt` off (warn only). Set `auto_interrupt: true` for unattended sessions.

---

## Persistent task tracking

A lightweight task tracker for the primary agent (HTTP/Bedrock backends only — subprocess and claude-cli agents don't receive these tools), stored in `~/.milk/tasks/<session-id>.json` (session-scoped) and `~/.milk/tasks/global.json` (cross-session, survives restart).

| Tool | Parameters | Returns |
|---|---|---|
| `create_task` | `title`, `tags?` | `{"id": "<8-char id>"}` |
| `update_task` | `id`, `status` (`pending`\|`in_progress`\|`done`\|`blocked`), `title?` | `"ok"` |
| `list_tasks` | `include_global?` | `[{id, title, status, tags}]` |
| `complete_task` | `id` | `"ok"` |

| Command | Description |
|---|---|
| `/tasks` | List session + global tasks inline |
| `/task done <id|title>` | Mark done — an id (prefix ≥ 4 chars) wins; a unique exact title resolves as the fallback; an ambiguous open title reports the id error rather than guessing |
| `/panel tasks` | Toggle the tasks side-panel (32 cols), auto-updates as the agent works |

The panel also opens itself the first time a task is created in the session (see [Keyboard shortcuts](#keyboard-shortcuts) for the auto-open/manual-override rule shared by all four side panels).

Two guards keep an agent that lost its context from re-planning the same work: the primary agent's user message carries a bounded system-reminder of the session's open tasks (15 tasks, 100 chars per title; background-job, workflow and tool-agent prompts don't get it), and `create_task` returns the existing open task when the new title matches an open one (case- and whitespace-insensitive) instead of piling up a copy.

Slash-command results (a `/task done` marking, for instance) are recorded as host-note user turns the model sees on its next turn — in the TUI and over ACP alike, with session-switch commands excluded.

---

## Background sub-agents

`spawn_background_agent` (ADR-0043 — see [docs/guides/tooling.md](tooling.md#spawn_background_agent-forking-yourself-for-background-research) for the tool itself) forks an inference-server-backed agent to research a self-contained question asynchronously, one job per call, tracked for the life of the session by a per-session job manager. The model-facing lifecycle tools (`status_background_agent`, `wait_background_agent`, `send_background_agent` — issue #250) let the spawning agent check on jobs, block on a result when genuinely dependent on it, and deliver follow-up input to a running job; the human side is `/bg`, `/bg show`, and `/bg stop`.

| Field | Default | Meaning |
|---|---|---|
| `max_background_agents` | `3` | Maximum number of background jobs allowed to actually execute concurrently per session; further calls queue rather than block the spawning turn. Non-positive values fall back to the default. |
| `background_agent_timeout_minutes` | `20` | Per-job hard timeout once a job starts executing (queue time doesn't count); a job still running past this is terminated as failed, not retried. Deliberately generous: loop detection (streak tracker, streaming n-gram monitor, duplicate-tool-call detection — all run unmodified on a background job) is the actual defense against a job that's *stuck*; this timeout only needs to catch one that's genuinely still working but never finishing. Non-positive values fall back to the default. |

Completed/failed jobs surface three ways: immediately in the TUI as each one finishes — a toast with the lifecycle notice (see [Notification toasts](#keyboard-shortcuts)) **and the job's result appended to the transcript** (the result is the job's content, not lifecycle noise: it is capped to the same budget the model receives, with `/bg show <id>` printing it in full, so it can never pass by unseen just because the model chose not to report it) plus the status bar (`» N background agent(s) running`); a live list in the background panel (`/panel background` or **F3** — label, status, elapsed time; mirrors the tasks/memory panels; opens itself the moment a job is spawned, not just once one finishes — see [Keyboard shortcuts](#keyboard-shortcuts); background shells started via `bash run_in_background` list in the same panel under `shells (n)` and double-click-attach to their live output — [ADR-0064](../adr/0064-background-shell-surface.md)); and, once the model is next free, an actual follow-up turn the agent produces automatically — no further input needed. Agent-initiated waves (the `spawn_background_agent` tool call) wait for every job in the wave to finish before that follow-up fires, so a multi-part research plan gets one consolidated report; a job the *user* spawns directly (**Ctrl+Enter** while the model is busy — requires terminal support for extended key protocols, or **Ctrl+J** as a universal fallback) delivers as soon as the model is free instead, since there's no wave to consolidate it with. **Background shells** ride the same delivery surface ([ADR-0100](../adr/0100-background-shell-completion-delivery.md) as amended): spawning one registers the interest — its completion (exit status whatever, 15-line output tail) is delivered with the next turn's prompt **and wakes that follow-up turn** as soon as it exits, exactly like a background agent job, so "report as soon as the watcher fires" is a mechanism, not a promise. A deliberate `kill_bash` isn't news and stays toast/panel-only.

The `/bg` slash command manages background agents — and background shells — interactively (one merged surface, [ADR-0064](../adr/0064-background-shell-surface.md)):

| Command | Action |
|---|---|
| `/bg` or `/bg list` | List all background agents and shells (ID, status, label/command, elapsed time) |
| `/bg show <id>` | Print one job's full result (status metadata, error, or result text — uncapped), or one shell's state and current output |
| `/bg start [--agent <name>] <task>` | Spawn a background agent to research `<task>` (same as Ctrl+Enter while busy, which has no flag and asks instead) |
| `/bg stop <id>` | Terminate a running background agent — or kill a background shell (`/bg stop s1` is the UI's `kill_bash`) — by its ID |

**Which agent runs a user-started job** works like a workflow role: `--agent <name>` takes any configured inference-server-backed agent or the aliases `primary` / `escalation`; without it the TUI shows a flyover picker (`background agent` — candidates listed with the default preselected, ↑↓/type to filter, Enter accepts, Esc cancels; the workflow role step uses the same face) whenever more than one such agent is configured. Untouched for 60s the picker runs the default itself — one key takes it over — so a fork asked for and then walked away from still runs. The default — a blank answer, the timed pick, ACP (which has no prompt), or `/bg start` with a single candidate — is the `background_agent` config key if set, otherwise the escalation agent's inference-server backend, else the primary's. The job carries the chosen agent's model and MCP servers, so a job on `gemma` sees only `gemma`'s `mcp_servers`. (A job an *agent* spawns with `spawn_background_agent` always forks that agent itself.)

`/bg` is safe to use while an agent turn is in progress (it never dispatches a new turn). Use `/bg list` to see job IDs, then `/bg stop job_N` to cancel one that's no longer needed.

The spawning agent has a model-facing equivalent to `/bg stop`: a `cancel_background_agent(job_id)` tool call, using the same cancellation path, for when the agent itself decides mid-turn that a job it spawned is no longer needed (e.g. the user's request changed).

**Watching a job (or workflow) live** (ADR-0047): double-click a job's row in the background panel (**F3**), or the workflow panel (**F4**) while a `/workflow` is running, to swap the main transcript for that job's/workflow's own live output — its tool calls and streamed text, kept off the main transcript the whole time, not just summarized after the fact. Esc peels one layer per press — the attach selection, then a focused panel's focus, then the detach — back to the main transcript, which keeps accumulating underneath the whole time. A workflow with a `parallel_group` (e.g. `swarm`) shows a header note there: its workers run without live output, so the fan-out stage shows only `[item N] started`/`done`/`failed` lines. The buffer keeps growing after the job/workflow finishes, so re-attaching (or never detaching) still shows the full output; nothing auto-detaches on completion. `obs.Debug` logs `attach.start`/`attach.stop` with the job/workflow ID and label, so this is checkable from `milk.log` even without watching the terminal live.

### Prompt queue (Enter while busy)

Typed input during a running turn has two dispositions (ADR-0083, amended by [ADR-0108](../adr/0108-mid-turn-steering.md)): **Enter** queues it — plain prompt text is steered into the *running* turn at its next model-request boundary (after a tool round, or when the streaming response ends, as a same-turn continuation), while anything the flush path must own (staged attachments, slash/bang commands, direct-bash shell text) — and whatever is still queued when the turn ends — flushes one per next turn, FIFO, before the background-followup and remote-input chain. Telegram input captured while busy steers the same way once the prompt queue is empty. ACP `session/prompt` does the same on its side of the wire — buffered with the same receipt, pulled by the running turn, with the serialize-behind-`turnMu` path kept for whatever cannot steer ([ACP integration](../reference/acp-integration.md)). **Ctrl+Enter**/**Ctrl+J** forks it to a background agent as before. Queueing is two-step and explicit: the first Enter announces both choices in the hint, the second Enter on the same gesture queues (any other key disarms the confirm). Ctrl+C drops the most recent queued prompt first — one press per entry — before falling through to its usual chain (clear input → interrupt the turn → quit). A queued entry takes the staged attachments and paste provenance with it, and its flush echoes with a `[queued]` label so no turn answers an invisible prompt. A delivered (steered) line also lands in the **session history** with its turn — recorded right after the prompt it rode, exactly once, like any other user message, so resume and escalation replay carry it ([ACP integration](../reference/acp-integration.md) notes the same record on its side, plus the `acp steer` log lines). The queued text enters the input history **at queue time** (issue #368): cancelling it — Ctrl+C undo, `/queue drop|clear`, a session switch — never loses what you typed, it stays reachable with Up / Ctrl+R (and its later flush does not append the entry a second time). The receipt line at queue time names the review surface: `/queue` (`list`, `show <n>`, `drop <n|last|all>`, `clear`), also visible as a `» N queued` status-bar chip. The queue is in-memory (cap 20, refused with a hint past it) and drops on session switch with a notice; `queue_while_busy: false` restores Enter's old hint-only behavior.

---

## Live configuration reload

milk watches `~/.milk/config.json` while the TUI is running; a save from another terminal is parsed and applied to in-memory state within ~200ms. `/reload` forces an immediate re-parse (useful after a symlink swap or atomic editor replace).

**What gets merged**: the global base is the state root's `config.json` — `~/.milk` by default, redirected by `--config-root` / `$MILK_CONFIG_ROOT` — deep-merged with a project-local overlay at `<dir>/.milk/config.json`, where `<dir>` is the *currently selected* directory: the bound session's cwd (the ACP client's workspace dir, or a `/resume`d session's dir), falling back to the process cwd. Resuming a session stored under another project re-merges against that project's overlay (and rebuilds the agents when the agent-relevant fields changed) — the overlay follows the session, not the launch directory. **Merge semantics (JSON Merge Patch, RFC 7386)**: keys the overlay omits inherit from global, keys it sets override — nested objects such as `otel` patch field-wise, never reset — and an explicit `null` clears a field. `agents` and `mcp_servers` entries merge **by name**: a partial same-name entry inherits every field it does not mention (an overlay can restate one agent's `model` without losing the global `api_key`, `url` or tool settings), overlay-only names append, and global-only names survive. **Bootstrapping the overlay**: `milk config init --empty` (TUI/ACP: `/config init empty`) creates the minimal `{}` overlay with no questions — unset fields keep inheriting from global — while `milk config init`'s wizard asks where to save (project or global — a blank answer means the project only when it already has an overlay — like its `Apply to local?` prompt; `milk config init --local|--global` and `/config init local|global` preselect the answer). The wizard's commit is **additive** ([ADR-0106](../adr/0106-additive-init-and-harness-import.md)): the answers merge into the existing config at the chosen scope — the primary agent is configured, a Claude Code escalation is set up, and everything else (MCP servers, routing rules, permissions, extra agents) is kept — and the wizard also offers to import MCP servers and provider keys found in Claude Code's or Claude Desktop's configs (`/mcp import` does the same outside the wizard). `milk config init --rebuild` (TUI/ACP: `/config init rebuild`, alias `reinit`) is the destructive alternative: the config is rebuilt from the wizard's answers alone, and the completion summary lists exactly what that reset. The CLI's `--local`/`--global` flags reach the TUI's config-writing commands as `--local`/`--global` tokens (`/agent add name=… --local`); without them a save goes to the overlay when one exists, else global. **Forward compatibility**: every typed save re-injects keys the running version does not recognize — top-level blocks, unknown sub-keys of known blocks, and unknown fields of same-name `agents`/`mcp_servers` entries — from the file it replaces, so a config written by a *newer* milk survives an edit by an older one. Known keys always come from the live config (deleting a known field or entry still persists; unmatched previous entries are not resurrected), files with no unknown keys are written back byte-for-byte with no layout churn, and session files under `~/.milk/sessions/` carry the same guarantee — they are durable user data too.

On success: `[milk] config reloaded`. On error: `[milk] config reload error: <reason>` — the existing in-memory config is kept, nothing crashes.

**Hot-reloaded**: scalar fields (`direct_bash`, `show_reasoning`, `sticky_escalation`, routing rules, OTel settings, …), agent configurations — when the `agents` list, `agent`/`escalation_agent`/`primary_alternative`/`escalation_alternative`, or the agent-as-tool list changes, the primary/escalation runners (and the role-parity alternates) are rebuilt in place (`[milk] agents rebuilt from config`; claude-cli, subprocess/aider-cli and local providers all included) and take effect on the next turn — and MCP server connections (stale connections closed and the toolset rebuilt for affected roles, gated on an actual change — a turn already in flight keeps its original snapshot). The same rebuild runs when `/config init` or `/agent add`/`/agent switch` commit a change, so a configured agent is usable immediately — no restart.

**Not hot-reloaded**: a running turn's config snapshot, and MCP OAuth authorization (still requires the interactive `/mcp auth <server>` flow).

**Availability is never frozen**: a rebuilt runner with a `run_cmd` has its server started right away (as at startup), and if an agent still reads unavailable when the runners were built — server booting, or config reloaded while it was down — every turn re-checks it (bounded, so a dead host can't stall a turn) and routes to it again as soon as it answers. No restart needed to recover. **Startup probes follow the same rule once** (issue #388): they run concurrently, each capped at 3s — a blackholed dependency costs one bounded wait at launch instead of an unbounded dial/HTTP timeout (single-prompt with both agents down still fails fast, after the bound), and the health verdict arriving late only corrects a status line, never a frozen one. The rebuild paths obey it too (issue #606): the availability pings behind a config hot-reload, `/resume`, `/alternates` or a credential refresh run under the same bounded probe, so a rebuild against a blackholed host costs one availability window — never the OS dial timeout that used to freeze the TUI for minutes.

**Transient failures retry themselves** (issue #391): a turn that dies on a transient network failure is re-attempted under one policy shared by every loop — standalone turns, workflow turns, tool-agent calls, background jobs and the streaming request layer — up to 2 extra attempts by default, waiting the exponential backoff (1s, 2s, 4s… hard-capped at 30s, plus up to 25% jitter so simultaneous failures don't retry in lockstep). The retryable class is connection-level: HTTP/2 stream resets/GOAWAY, TLS handshake timeouts, connection refused/reset/unreachable, temporary DNS, truncated responses — failures a retry can outlive, several of which (everything before an HTTP/2 stream exists) used to be classified non-retryable and killed the turn on attempt 1. Each retry announces itself in the transcript as `[transient error, retrying 1/2: …]`; workflow runs stream the same line. Never retried: HTTP status errors (auth, quota), context cancellation, turn-level deadlines, and any turn that already ran tools (its side effects exist — restarting blind would redo them). Tune per agent under `limits`: `turn_retries` (0 = default, negative = disabled) and `turn_retry_backoff_max_secs` — see [providers.md — limits](providers.md).

### Recovering from a corrupted `config.json`

Two safety nets:
- **While running**: the reload path above keeps the last-known-good in-memory config on a parse error — nothing is lost, the session keeps working.
- **At startup**: if `config.json` fails to parse, milk falls back to `config.json.bak` (refreshed on every successful save/parse) and starts with a warning instead of refusing to launch. Only a `config.json` that was *never* successfully loaded before (no backup exists yet) hard-fails, pointing at `milk config open`.

---

## Self-update

`/update install` (TUI, ACP) and `milk update install` (CLI) download the release, verify its SHA-256 and replace the running binary. The running process always keeps the old version until you **restart the milk process/agent** — a new session alone does not pick the new version up.

- **Install channel** (issue #508): the installers stamp how the binary arrived — a `<binary>.channel` file beside it (`channel: pypi` for the wheel, `channel: npm` for the npm package, `channel: install.sh` for the script). On a pip/npm install, `/update install` **refuses to replace the file the package manager owns** — the manager would silently revert the update on its next install — and routes instead: `pip install -U milkai` / `npm install -g milkai@latest`. To override, force it: **`/update install force`** (TUI/ACP, shorthand `/update force`) or **`milk update install --force`** (CLI), which prints the revert caveat before installing. `install.sh` installs and binaries without a stamp (direct builds, installs predating this stamp) update in place as before; `check`, `status` and `skip` are unaffected on every channel. The stamp records who owns the *path*, not what is in the binary: a forced in-place update leaves it in place, because the package manager will still overwrite that path later.

- **POSIX**: one atomic rename over the binary; the running process keeps its (now unlinked) image and the restart lands on the new version.
- **Windows**: an executing image is locked against writes but *can be renamed*, so milk renames the running `milk.exe` aside to `milk.exe.old`, moves the verified download into place and keeps running the renamed image until restart; the leftover `milk.exe.old` is deleted at a later start (it stays locked while any milk instance executes it).
- **Windows, rename denied** (antivirus, exclusive lock, Program Files ACLs): the download is staged as `milk.exe.new` instead. `updater.StartupUpdate` runs at every process start and swaps the staged file in — retried each start until it succeeds, so the update applies *lazily on restart* — and `/update install` reports `staged — … applied on next start` rather than failing. Only when staging is also denied does milk fall back to the manual path (the temp file path is printed for a hand replace).

---

## Graceful degradation

| Primary agent | Escalation agent | Behavior |
|---|---|---|
| up | available (any provider) | normal routing |
| down | available, configured (`escalation_agent` set, or a `claude` entry) | warn once per session, route everything to escalation |
| down, with `primary_alternative` set and reachable | available (any provider) | run the turn on the primary alternate — same role, announced once (`[milk] primary unavailable — running on <name>`); the configured primary resumes on the next turn's re-check (issue #596) |
| up | unreachable, with `escalation_alternative` set and reachable | run the turn on the escalation alternate — role parity, not a downgrade (issue #596) |
| down | only the built-in Claude CLI default | **ask** before running a turn on it (default No, once per session; ADR-0055) — set `escalation_agent: "claude"` to make it automatic |
| up | only the built-in Claude CLI default | `/escalate`, router escalation and the model's `escalate()` also ask before the first use in a session |
| up | unavailable/not installed | warn once per session, stay primary-only |
| down | unavailable | single-prompt: error and exit. TUI: the turn is still attempted and reports the real request error (a failed health ping alone never blocks a turn) |

---

## Remote oversight (Telegram)

Forward agent activity and permission prompts to a mobile device.

**Quick setup** (interactive wizard): `/setup telegram` — paste your bot token from @BotFather, message the bot, milk resolves your chat ID and saves the config automatically.

**Manual config** (token/chat_id redacted — get these from @BotFather and your first message to the bot):

```json
{
  "remote_oversight": {
    "backend": "telegram",
    "telegram": { "token": "<bot-token-from-botfather>", "chat_id": "<your-numeric-chat-id>" },
    "perm_timeout_secs": 120,
    "timeout_action": "deny",
    "notify_tools": true,
    "busy_indicator": true
  }
}
```

**Enable levels at runtime** (credentials preserved): `/setup telegram on` (full notifications) / `/setup telegram lite` (oversight on, tool notifications off — response text, turn status and permission asks still reach you) / `/setup telegram off`.

**Startup never waits on the backend** (issue #388): the notifier is built without touching the network and verified in the background — the poll loop starts only after `getMe` answers (10s bound, retried at +10s/+30s/+60s: a transient startup blip no longer disables oversight for the whole session, issue #439), and only after every attempt fails does oversight switch off with the warning in the transcript (stderr under `serve`) instead of stalling the launch — `/setup telegram on` re-arms it. The "oversight active" announcement fires on success. A blocked `api.telegram.org` costs milk nothing at startup.

| Key | Default | Description |
|---|---|---|
| `backend` | `""` | `"telegram"` to enable, `""` to disable |
| `perm_timeout_secs` | 120 | Wait time for a remote permission reply before `timeout_action` — honoured for foreground prompts too, shown on the prompt as a live countdown |
| `timeout_action` | `"deny"` | `"allow"` or `"deny"` on timeout |
| `notify_tools` | `true` | Forward tool-call notifications (the knob `/setup telegram on|lite` presets) |
| `busy_indicator` | `true` | Show the agent's live business status (💭 thinking…/⌨️ typing…/⏳ waiting for you…) while a turn runs |

**Forwarded**: turn start (agent, target, prompt snippet — workflow turns labeled `workflow:<role>`), tool calls and results (summaries kept to ~500 chars), response text (relayed in full — long responses are split into ordered chunks under Telegram's 4096-character message limit, never trimmed; each chunk carries a `(n/m)` part marker), permission prompts with y/n reply — or `a`/`d` to answer that and all remaining tool asks that way (issue #302's session mode; not offered on safety confirmations) — (first response from either surface wins). **Busy indicator** (`busy_indicator`, issues #284/#286): while a turn runs, its 🔄 turn-start message carries a **status line edited in place** — `💭 thinking… m:ss` while the agent reasons and works tools, `⌨️ typing… m:ss` while response segments stream, and `⏳ waiting for you… m:ss` for the whole of a remote ask (instead of the old silent pause) — with the elapsed counter ticking and state changes rendering immediately. It is *not an extra message*: the line is stripped again when the turn ends, returning the 🔄 message to its bare two lines, so nothing permanent lands in the transcript. The native `typing…` chat action runs **only while text actually streams** (at a rate-limit-safe cadence ≥5s, where its fixed label is accurate); non-turn notices (startup, `/setup telegram` confirmations) never engage any of it, `retry_after` is honored, and a lost turn-start message id degrades to "no status line" rather than a failure. Every permission ask reaches the remote surface in both hosts — the claude-cli escalation agent's tool prompts, the local agent's tool prompts and safety confirmations (e.g. the doom-loop gate's "allow it to continue?"), and background-job tool prompts — not just the ones a given provider path happens to render locally.

**Tool styling** (ADR-0070, issue #290): tool lines are quiet single-line tags mirroring the TUI's dim hints (ADR-0026) — italic tool name + inline-code summary (`» _Bash_ · \`grep …\``, `📤 _Bash_ · \`…\``), never bold; **error results stay bold** (`❌ *Bash* error · \`…\``) so failures are never quietly dimmed. Summaries are flattened (newlines → ` ⏎ `, multi-line MarkdownV2 code spans parse unreliably) and capped rune-safe (use 200 / result 497 runes), which also keeps every unchunked tool send far under Telegram's 4096-unit limit — a preview too large used to make the message silently vanish.

**Delivery policy** (ADR-0109, issues #439/#449): messages are paced *before* the wire at Telegram's published limits — a token bucket at 1 message/second per private chat (20/minute once the chat is a group; bursts up to 2) plus a 25/s global headroom — so long sessions stop causing flood penalties instead of only waiting them out; chunks each take a slot (a long reply drains ~1/s, by design). One **shared penalty gate**: any method's `429 retry_after` (send, status edit, typing action) holds *every* method off the wire, only forward. Failures are never silent: the chunk part marker `(n/m)` and every literal backslash are now escaped (the unescaped forms were live-verified 400s — the original vanished-chunk bug), a MarkdownV2 `400 can't parse entities` is re-sent **once as plain text** so content survives even a residual parse failure, other failures and queue overflows are logged to `milk.log`/`logs.jsonl`, long-penalty drops are counted and end with **one summary message** in the chat ("N messages dropped during a flood penalty") when the gate clears, and `getUpdates` errors back off 3s→30s with a `poll_gap` warning after >24h outages (Telegram expires queued updates). Counters: `Notifier.Stats()` (`sent`, `paced_wait`, `flood_wait_429`, `flood_dropped`, `plain_fallback`, `send_failed`, `overflow`).

**Background asks (timed answer)**: permission asks from background jobs, workflow steps, and safety confirmations like the doom-loop gate surface everywhere — the main TUI prompt queue (with a countdown and `a`/`d` bulk answers) and the remote surface — instead of failing closed. Each ask carries a **timed answer**: if neither surface replies before the deadline, the configured default applies (default `deny` after 360s). Configure it in `~/.milk/config.json`:

```json
{
  "permissions": {
    "background_timeout_secs": 360,
    "background_default": "deny",
    "safety_timeout_secs": 360,
    "safety_default": "deny"
  }
}
```

`safety_*` governs the doom-loop gate's unattended confirmations only (separate from tool asks on purpose — `safety_default: "allow"` re-enables unattended runaway loops and warns at startup). Override both for the session with `/permissions default allow|deny [safety]` and `/permissions timeout <secs> [safety]`; `/permissions` lists the policy and any pending asks. Foreground asks race direct input and remote oversight with no ask deadline; `timeout_action` (above) resolves remote-side silence after `perm_timeout_secs` — and the prompt announces it, carrying the same fuse as a live countdown (`auto-deny in 1m58s`, refreshed to the remaining time and shown in the status bar) so the configured timeout is honoured, never invisible. A withdrawn prompt's transcript note says who resolved it (`(answered via remote oversight)`, `(remote oversight timed out — deny applied)`, `(timed answer — deny applied)`), a TUI answer in the same instant as a dismissal wins the tie, and the status bar's countdown for a timed ask is clamped to the ask's own context so it never counts past the ask's real end. Background asks hold the remote's prompt slot until their deadline instead (remote silence there is the timed answer's, and a late reply must not land as a typed chat message); questions hold until a reply or the ask's end — they have no timeout action. `dangerously_skip_permissions` keeps auto-approving tool asks (including background ones) but never bypasses the doom-loop gate.

**Session permission mode (allow all / deny all)**: a turn that touches several tools used to mean one prompt after another. At any permission prompt, `a` answers it *and* every later tool ask in the session (`allow-all`), `d` does the same for denials (`deny-all`) — the prompt reads `Allow? [Y/n/a/d]`, and the same keys still answer a whole queued burst in one keystroke. Over ACP the equivalent is the `Always allow` / `Always deny` option in the client's permission dialog. The mode is session-only (like `/skip-permissions`): it never writes the persistent grant store, it is visible in the TUI status bar as `[perms: allow-all|deny-all]` and in `/permissions`, and it is cleared with `/permissions mode off` or by any `/skip-permissions on|off` toggle. It answers **tool asks only** — the doom-loop safety gate keeps prompting no matter the mode. Remote oversight gets the same choice: a Telegram reply of `a`/`d` to a permission prompt sets the mode (the prompt offers it only where the mode applies — safety confirmations keep their plain `y`/`n` wording), and `/permissions mode …` typed into the chat works too.

**Remote input**: any message sent to the bot is injected as a new turn (`[telegram] …` in the transcript); queued while a turn is in progress, delivered as the next turn once it completes — except a message **starting with** `/interrupt` (first token: exact, or `/interrupt <words>`; mid-input occurrences are ordinary text like every other slash command), which acts immediately: it cancels the running turn instead of queueing (issue #288, the Ctrl+C equivalent for surfaces without Ctrl+C; the TUI and ACP accept it as a regular slash command too).

**Questions (`ask_user`)**: the agent's clarifying questions are relayed too — the question and its options are posted to the chat and any reply is returned to the agent as the answer, through the same three-source ask layer as permission prompts (direct input, this remote surface, and — for unattended asks only — the timed answer). Silence is never an answer here: unlike permission prompts there is no remote timeout action, and the timed "no answer" only ever applies to background questions at their deadline.

**Over ACP** (`milk serve --acp`): everything above runs too, with one notifier per serve process — permission prompts race the ACP client (first answer wins, remote asks serialized process-wide), and bot messages run as turns in the live session the user touched most recently (queued until one exists if none do), echoed to the client as ordinary user messages. See docs/reference/acp-integration.md's "Remote oversight (Telegram)" section.

---

## Inline diff view

When an agent calls `edit_file`/`write_file` (primary) or `Edit`/`Write` (Claude CLI), milk renders a colored inline diff in the transcript right after the call's fold container (the tool block that replaced the streamed `»` hint line — see [Tool blocks](#keyboard-shortcuts) below) — deleted lines in red, added in green, 3 lines of context on each side.

## Idle tips

Below the input area, milk shows a one-line **idle tip** (`tip: …`) while you work — short one-liners for features and key bindings you might not know about (`@`-path references, `!` direct bash, `ctrl+r` history search, the F1-F6 panels, `ctrl+enter` background agents, …). The line rotates every 20 seconds while nothing is running, freezing while a turn executes or a prompt is pending. It sits in the same slot as the tab-completion hints and yields to them whenever they are up. The tip spans the full window width — it sits below the side panels (which end on the row above), so open panels never narrow it.

Three content sources, in precedence order (see ADR-0061):

1. **Contextual hints** — derived from live state at render time, so always fresh: no primary agent configured → `/config init`; an update waiting → `/update install` with the release tag.
2. **Curated tips** — hand-written one-liners in priority order; a fresh session starts at the most valuable ones.
3. **Registry-derived tips** — generated from the slash-command registry, so every command has a tip that cannot drift from the real command set.

`/tips` shows the current state and where the shown tip sits in the rotation. `/tips off` hides the line (persisted as `show_tips` in config; it is on by default), `/tips on` brings it back.

Tips are browsable, not just rotatable:

- `/tips next` / `/tips prev` step through the pool (wrapping at both ends) — or press **Alt+Up / Alt+Down**, the shortcut the tip line itself references at its right edge (`· prev/next: Alt+Up/Down`; dropped on narrow terminals). Every manual move also restarts the 20-second cycling timer (the tick in flight is dropped), so a browsed tip is never cut short by the old schedule, and pins the tip over contextual hints until the next automatic rotation step.
- `/tips pick` lists every tip with its number (`*` marks the one showing); `/tips pick <n>` jumps to a tip number, `/tips pick <text>` jumps to the tip matching `<text>` (listing candidates when several match). A picked tip is echoed to the transcript at full width.
- `/tips search <query>` lists the tips whose text contains `<query>` (case-insensitive).

## Keyboard shortcuts

| Shortcut | Action |
|---|---|
| **Enter** | Submit prompt / accept tab completion (accepting a completion or hint works while an agent turn is running too — only plain Enter-as-submission is trapped mid-turn) |
| **Ctrl+Enter** | Spawn a background agent from the current input (while an agent turn is in progress). **Ctrl+J** works as a universal fallback in terminals without extended key protocols. |
| **Enter** (while busy) | Two-step disposition: the first Enter shows the hint (queue vs fork), the second queues the input — steered into the running turn on its next step, else flushed as the next turn (ADR-0108) — `/queue` reviews it, `/queue drop last` undoes. `queue_while_busy: false` restores the hint-only behavior. A **focused panel keeps Enter** while a turn runs: it runs the cursor row's action (the double-click twin) and never queues — the disposition applies only when focus is on the input. |
| **Tab** | Cycle slash-command and @-path completions (also available while a turn is in progress). `@` paths come from a cached index of the project's tracked and untracked-not-ignored files (git's own ignore rules; a bounded, ballast-pruning walk outside git), ranked file-name-prefix first — see ADR-0057 |
| **Shift-Tab** | Reverse cycle completions |
| **Ctrl-C** | Copy selection → clear input → cancel the running turn → quit (double press; also cancels a running workflow — to stop only the workflow use `/workflow cancel`) |
| **Ctrl-D** | Quit (when input is empty) |
| **Ctrl-R** | Search your input history backward (the session's entries first; `/history` switches corpora) |
| **Ctrl-S** | Search your input history forward |
| **Ctrl-Left/Right** | Word navigation |
| **Shift-Arrows** | Text selection (transcript and input) |
| **Ctrl-X** | Cut selected input text |
| **F1 / F2 / F3 / F4 / F5 / F6** | Show/hide the memory / tasks / background-agents / workflow / project tree / git graph panel — same effect as `/panel <name>`. Works in any mode, including mid-turn. |
| **Shift+PgUp / Shift+PgDown** (also **Tab / Shift+Tab**) | Move keyboard focus through `[main, visible panels…]` (fixed left-to-right order, wrapping — hidden panels are skipped; the cycle always includes the main area, so rotation is the way back to the input). **Tab/Shift+Tab are aliases only when the main area holds focus and there is nothing to complete under the cursor** — completion always wins on the input, and inside completion context (inline hints or an `@`-token under the cursor) they **never** rotate even when the build has no candidates right now — that Tab is a no-op, not a focus steal (user report: `tab MUST NOT be swallowed by panel focus management`). **While a panel holds focus, Tab/Shift+Tab rotate outright** — completion context belongs to the input, and typing would have handed focus back anyway (user report, second round: "if focus is on panels, tab must be read for panels navigation"). Bare Tab is free at the terminal level (terminal tab-switching lives on Ctrl+Tab), so no chord is lost. The focused panel shows a focus tint and the input dims while focus is elsewhere ([ADR-0103](../adr/0103-keyboard-panel-focus.md)); typing any text — and the text-editing keys (Backspace, Delete) — hands focus right back to the input, keystroke included, so the edit lands the moment focus arrives. |
| **PgUp / PgDown** | Page whatever holds keyboard focus: the focused side panel (half a panel at a time, same clamps as the wheel) or — when the main area is focused, the default — the transcript, exactly as before. (The ctrl+u/ctrl+f paging aliases were retired when ctrl+f became the find key, issue #595.) A left click in any panel focuses it — but every side panel defers that focus behind a 400 ms double-click window (single = focus only, double = the panel's action, which must never move focus), and the release only counts as a click when press and release are close together (holding the button down is not a normal click) while a drag selection never moves focus at all; a click in the transcript/input returns focus to main immediately (the wheel never moves focus). |
| **↑ / ↓** | Move the focused panel's row cursor — the row wears the selection highlight, and the panel scrolls to follow it. **Enter** runs that row's action, exactly like a double click (expand, preview, attach — only rows carrying an item act; headers and blanks are a no-op) and never submits the input. All of it — rotation, cursor, Enter, paging, **Esc back to main** — stays live while a preview or live attachment owns the main area (Esc peels one layer per press: selections, then a focused panel's focus, then detach; the attached content pages with pgup/pgdn when main holds focus). |
| **Ctrl+F / Ctrl+Shift+G** | Open the find bar (issue #595): `/query 3/47` in the hint slot, matching case-insensitively wherever the keyboard is — the **transcript** (every hit underlined, the current one reverse-video, stepping scrolls it into view), the **focused side panel** (rows filter down to the matches — the title stays — and stepping moves the row cursor), or an **attached view** (background job / workflow / preview). Opening always starts with an empty query. Ctrl+F steps forward, Ctrl+Shift+G backward (the browser find-previous chord — ctrl+shift+f stays Windows Terminal's own search); **↑/↓ walk the search history** — the accepted queries (Enter), newest first, with the live query restored past the newest. Enter jumps and closes the bar keeping the highlights (until the next open), Esc closes and clears, and Ctrl+C closes the bar and falls through to interrupt/quit in the same press. While the bar is open it owns every key (typed text extends the query) — except over the embedded shell, where ctrl+f/ctrl+u stay readline keys. |
| **Alt+Up / Alt+Down** | Show the previous / next idle tip (same as `/tips prev`, `/tips next`). Referenced at the right edge of every tip line. |
| **Ctrl+G** | Dismiss all open notification toasts (history stays: `/notifications`) |
| **Ctrl+O** | Open the command palette: filter the slash commands, Enter puts the command in the input line (Esc closes) |
| `/keys` | List every shortcut (panels, navigation, input) from the one key registry (`keymap.go`) |
| **Ctrl+T** | Toggle the most recent thinking block — the one still streaming, else the last completed one (works during streaming). Reasoning renders as foldable blocks, folded by default (streaming included — the header's line count updates live as reasoning arrives): click a `▸ thinking · N lines` header to expand/collapse just that block. |

Turn-unrelated informational events — fold-state changes, panel open/close, panel content events, background-job lifecycle, credential refreshes — surface as floating toasts in the top-right corner (timestamped, each with the related slash-command hint, auto-expiring after a few seconds). They are **not** part of the transcript; `/notifications` shows the full history with timestamps (`/notifications clear` empties them). Tool calls and turn-bound output stay in the transcript. Every panel announces its content events at background-job granularity (issue #347, [ADR-0095](../adr/0095-panel-content-events.md)): each observed occurrence toasts whether or not the panel is open — git (`branch switched to …`, `working tree has N change(s)`, `working tree clean`), project (`N file(s) … changed this session`, `session changeset clean`), tasks (`task created/removed: …`, `task …: done`, `all tasks done`), workflow (`started`/`finished`/`failed`/`interrupted`/`is waiting for your answers`), memory (`N percept(s)`). A repeat occurrence toasts again — the edge/one-shot semantics live in the auto-open layer below, never in the notifications. One deliberate exception: a finished background job's *result* is content rather than lifecycle noise and is appended to the transcript as the job completes (capped to the model's delivery budget, `/bg show <id>` for the rest — see [Background sub-agents](#background-sub-agents)); only its lifecycle *notice* stays toast-only.

Each panel's title shows its shortcut (e.g. `tasks    F2`) as a reminder. The tasks, background-agents, and workflow panels also open themselves automatically the moment their content becomes active — a task is created, a background job starts, a workflow launches — so you don't have to notice and press the shortcut first; the memory panel follows the same content-driven rule (it is closed by default and opens when the percept store has content), and the git and project panels open on content *arriving from a clean previous state* — the working tree going dirty or the branch switching, the session changeset going from empty to non-empty (issue #347, [ADR-0095](../adr/0095-panel-content-events.md)); mere drift while already dirty never moves the layout. The whole behaviour is a preference: `/panel autoopen off` (config `panel_auto_open`, default on) makes panels open *only* when you ask — no auto-opens, no startup opens — and `/panel autoopen on` restores it ([ADR-0087](../adr/0087-panel-auto-open-master-switch.md)). Manually toggling a panel (`/panel <name>` or its F-key) overrides this in either direction while you work: closing a panel sticks for the content you dismissed it over, and the veto expires the moment that content finalizes — every task done, no background job still running, the workflow completed or cleared, the percept store emptied by `/forget`, the working tree clean, the session changeset empty — so the *next* new content brings the panel back (ADR-0059); closing a panel whose content has already settled never locks it out in the first place. With `remember_panel_state` on (the default) your open/closed choice is *also* saved per folder to `~/.milk/panel-state/<name>-<hash>.json` (preferences follow the project, never another folder's session) and restored at startup — as startup layout only: a remembered close does not block new content from auto-opening the panel ([ADR-0078](../adr/0078-persisted-panel-state.md) as amended by [ADR-0087](../adr/0087-panel-auto-open-master-switch.md)). Set `"remember_panel_state": false` for session-only panels with nothing read or written. When two or more panels are open, every other one (by left-to-right position among the panels currently showing, not a fixed panel) gets a subtle background tint so adjacent panels are easier to tell apart — and the panel that holds **keyboard focus** ([ADR-0103](../adr/0103-keyboard-panel-focus.md), **Shift+PgUp/PgDown** (or **Tab/Shift+Tab** when nothing is completing), or a click) overrides that parity tint with its own focus tint, body and scrollbar alike.

When the terminal is too narrow to fit every open panel, the open panels split into two sets **by position**: the *free* ones — the leftmost open panels — fill the columns in their fixed left-to-right order, and the *grouped* ones — the rightmost open panels, the ones past the free columns — are tabbed together in the last column. The grouped ones are always the rightmost ones between the opened ones: the two sets never change while the open panels and the width stay the same, and when everything fits there is no group at all. Between the grouped ones, the fresher one is on top — its content fills the group column — while the labels keep their fixed f1–f6 order even on selection — picking a top moves only the styling and the content, never the labels — and this whole model runs on **every theme** since [ADR-0098](../adr/0098-one-panel-layout-every-theme.md): supermilk's skin no longer docks panels into one slot, it splits exactly like theme "off"; a content event on a grouped panel (a new task, a job update, workflow progress, a new percept, a file or commit change) lifts it to the top of its group instead of moving columns around, and pressing a panel's shortcut (F1–F6 or `/panel <name>`) for a grouped panel brings *that* panel to the top instead of closing it — your interest outranks every content event, and a second press closes it once it is on screen. The transcript always keeps at least 40 columns ([ADR-0089](../adr/0089-side-panel-width-budget.md), [ADR-0096](../adr/0096-width-budget-overflow-tabs.md), [ADR-0098](../adr/0098-one-panel-layout-every-theme.md), issue #373). The column count can be pinned with the config key **`max_shown_panels`** (0/absent = the width budget decides; `1` = the one-column experience — every open panel behind the group column's strip, still switchable by clicking, on any theme), read live on every layout pass, so a `/reload` or a saved config applies immediately. The group column's title row is the tab strip: labels from column 0, the plain title replaced (not repeated — the top's name shows once, as its own underlined tab); clicking a grouped tab moves that panel to the top of its group and clicking the top's own tab does nothing — tab clicks never close anything (closing stays on the F-key / `/panel` press).

**Project tree and git graph** (issue #206, [ADR-0066](../adr/0066-project-tree-and-git-graph-panels.md)): `/panel files` (**F5**, legacy alias `project`) shows the working directory's file tree — backed by the same git file listing the `@`-completion uses, top-level directories expanded, deeper ones collapsed; a **single click only focuses the panel** — every row type, the *uniform* TUI-wide cadence (one click is focus, never content) — and a **double click acts**: a directory expands/collapses in place, a file previews in the main area — **as a full-file diff when the file has working-tree changes** (modified: the whole file, every unchanged line shown dim with the changes in the transcript's green/red; untracked: a whole-file added diff), **as raw contents otherwise** (Esc returns to the transcript) — while a **triple click** on a file inserts an `@`-mention into the input. The **changes-summary line** (`changes …`) is a preview row of its own: its double click (or Enter) attaches the **project-wide working tree** (`git status --short` + the diff vs HEAD in the same palette — status list plain, summary context) — the project-wide diff lives here alone, file rows always stay scoped to their own path. Previews open at the **top** of their content; live job/workflow attachments keep their sticky-bottom rule. `/panel git` (**F6**) shows the commit graph — lanes laid out in code from `git log` parent hashes, current branch and dirty count on top; **double-click a commit** to see its summary and diff in the main area, or **double-click the branch/status header itself for the working tree's complete local state** (`git status --short` plus the diff vs HEAD in the same palette — status list plain, summary context; a clean tree answers `working tree clean` without running the diff). Both refresh every few seconds while open and degrade gracefully outside a git repo (the tree falls back to a pruned walk; the graph shows a note) — and a *transient* probe failure (a checkout mid-run, a slow `git log` hitting its timeout) keeps the last good header and graph instead of flashing a false "not a git repository", retrying on the next tick; a freshly initialized repo shows its branch (`no commits yet`) rather than a false "not a repository" verdict (issue #374). The panels sit to the right of the workflow panel; their content events toast like every other panel's (issue #347) and auto-open only on the clean→dirty / empty→non-empty edges described above.

**Multi-root workspace** (issue #501, [ADR-0110](../adr/0110-multi-root-panels.md)): both panels can show a second root next to the session cwd (two roots total) — managed by the top-level **`/root`** command: `/root list` numbers the roots (0 is the session cwd and is never removable), `/root add <path>` opens another directory (`@`-paths and `~` accepted; duplicates and the cwd refused), `/root remove <path|#n>` closes one by path or list number (it never stats, so a vanished directory is still removable). A static dim hint at the bottom of the file tree (`· /root add <path> …`, shown while another root fits) points at the command. Two roots render **side by side as columns in a doubled-width panel** (`left │ right`) — both trees visible at once; the keyboard cursor walks the grid cells with ↑↓ and Enter acts on the cell it is on, and the wheel scrolls the panel window weighted like the transcript (spring-glided). Row ids and directory-expansion state are root-qualified (`r1:src/main.go`) so two roots can hold the same path without colliding, while a single root renders exactly as before — bare ids, no headings. **Previews, diffs and `git show` resolve against the row's owning root**, not the cwd; the triple-click `@`-mention emits a cwd-relative path when the file lives under the cwd and an absolute one otherwise (both resolve in the input). The git panel draws one section per repo — its header row (`⌂ <label> ⎇ <branch> ✎N`) doubles as that root's working-tree preview. Roots persist folder-bound with the panel state (relative to the cwd when under it, absolute otherwise — a moved checkout keeps resolving) behind the same `remember_panel_state` gate; with it off they are session-only. The 3s tick fetches all roots in parallel off the UI goroutine, each through its own TTL-cached index; a *transient* git failure on one root keeps that root's last good graph without touching the others. The session changeset stays cwd-scoped: only root 0 shows change glyphs and drives panel auto-open — extra roots are views, not event sources.

**Reasoning blocks** (issue #208, [ADR-0067](../adr/0067-thinking-first-class-view.md)): reasoning is a view of its own, not dim text mixed into the transcript. Each reasoning run renders as a fold container — a one-line header (`▸ thinking · N lines` folded, `▾ thinking · N lines` expanded, `· streaming` on a block you opened while it is still arriving) with the body shown only when expanded. Fold containers render on their **own background** (the thinking surface) — a full-row surface: every row of the container (header, body lines, blank lines and word-wrap continuation rows alike) paints the background across the whole row width, not just behind the glyphs — so the reasoning region is a visibly different surface from the standard transcript at every fold state. The header is information-only: glyph, line count and fold/streaming state, never a key hint (those live in `/help` and the idle tips). **Blocks are folded by default at all times — streaming or complete, no auto-open** (long reasoning doesn't flood the transcript): while reasoning streams in you see the same single `▸ thinking · N lines` header as a completed block, with the line count updating live. Click a header to expand/collapse just that block, or press **Ctrl+T** to toggle the most recent block (the streaming one, if any) — either action pins the block, so one you opened mid-stream stays open when streaming ends and only blocks you never touched remain folded. Press **Ctrl+T** twice within half a second to fold **every** fold container at once — thinking and tool blocks alike (the `/think collapse` + `/tools collapse` gesture in one key; silent, like all keyboard folds; a held key settles into the same fold-all). **A new block keeps the folding status the previous one was left in** (folded by default; open-and-pinned while you're watching) — open one and the rest arrive open, fold one and the next arrive folded. **A new turn collapses the previous turns' blocks** while that status is folded — `/think expand` means "expand all" and thereby defines the current default, so in that mode the tidy does not run at all and older turns keep their blocks expanded (the tidy is display-only and never changes the fold status itself). `/think expand` / `/think collapse` for all blocks at once, and `/think view` swaps the main area to a thinking-only stream (Esc returns). There is no hidden mode — every block always shows its header row — and `/think on|off` are gone; bare `/think` reports block count and fold state. The *starting* status is a config knob (`think_fold_default`, default `folded`): `"expanded"` seeds every session so blocks arrive open and the tidy is opted out from the start — per-session actions still win for the rest of the session, and a session switch re-seeds it. Loop detection and session history keep consuming reasoning regardless of fold state. The fold commands are TUI-only; over ACP, `/think on|off` keeps its data-plane meaning (relay or withhold `agent_thought_chunk` updates, seeded from `show_reasoning` in config) — TUI fold state is independent of it.

**Tool blocks** ([ADR-0102](../adr/0102-tool-call-fold-containers.md)): every main-turn tool call renders as the tool-side fold container instead of the old one-line `» name: summary` hint — same machinery as the reasoning blocks, same fold surface, folded by default. Header: `▸ bash · git status — 34 lines` (truncated to one row), `· running` until the outcome lands, `· error` on a failed one; expanded shows the **full input** (pretty-printed arguments) and the **full output** (the same capped bytes the model consumed — never more than the model saw). Click a header to toggle (the Ctrl+T double-press folds these with the thinking blocks); `/tools expand|collapse` pin all blocks (defining the tidy status, exactly like `/think expand`), `/tools view` swaps the main area to a tool-only stream, bare `/tools` reports counts and fold state (busy-safe, TUI-only). A new turn collapses the previous turns' blocks while the status is folded; a call still running when the turn ends closes outcome-less (args-only body). Only the **main turn's stream** gets containers: the ownership test lives in the view callback's output-writer gate, so background jobs, workflow buffers and agent-as-tool runs keep their streamed `»` hints unchanged — a workflow's live view receives the old hint line verbatim (translated from the same message), and `AskUserQuestion` keeps its prompt-only suppression. The file-edit diff renders right after the container (the position it had behind the hint). Blocks are session view state: a `/resume` switch drops them with the transcript they anchor into, and they are not replayed from the persisted trail on restart (resume parity with reasoning blocks).
