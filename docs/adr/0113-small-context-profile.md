# 113. Small context profile — fit the prompt, the tools and the trails to the window

Date: 2026-12-08

Status: Accepted

## Context

A pi-vs-milk comparison on a local model (`gemma-4-E4B-it` Q4, llama.cpp, 32K-token window, three reps of an eight-turn long-session scenario) showed that milk adapted to a small window only under pressure. Before any pressure, it sent a 32K-window model what it sends a 1M-window one:

- **System prompt**: the `standard` tier, 8.5 KB.
- **Tools**: 30 schemas, 9.1 KB. They included `escalate` (no escalation agent was configured, so the implicit Claude CLI default would refuse a headless call), `start_workflow` (single-prompt mode has no workflow host), and `web_fetch` / `http_request` (no use in a coding task).
- **Thresholds**: these were absolute.
  - `tool_search` "auto" engages only when it saves 8 KB.
  - Trail replay compacts at 160 KB of expanded trails (ADR-0112), more than the whole 98 KB message budget of a 32K window.

The only window-aware parts were reactive:

- the message-budget trim (window × 3 chars);
- the context-reduction ladder (55/65/75% of the usable window);
- the tool-result cap (window × 0.4 bytes);
- the iteration budget.

The first request of every turn spent about 17.6 KB, over an eighth of the window, before the conversation began. Over a run, milk sent 571K tokens to pi's 171K. The model used `bash` for 5% of its calls, against pi's 28% (pi offers four tools).

## Decision

**A context profile, chosen from the window, shapes the prompt, the tool list and the retention thresholds before the first request.**

- **`context_profile`** (per agent: `auto` default, `small`, `standard`). Under `auto`, the profile is `small` when the agent's known window (`context_window_tokens`, or the models.dev match) is at most 64K tokens (`config.SmallContextWindowTokens`). An unknown window stays `standard`.
- **Small profile, prompt.** The system prompt tier defaults to `lean`, and the memory guidance stays in, since cross-session recall is the part of the family guidance small models need most. An explicit `system_prompt_tier` wins.
- **Small profile, tools.** `tool_search` always engages (`tool_search_min_savings` −1) and sends no stubs (stub cap −1). The wire carries:
  - the core coding tools;
  - the memory tools;
  - every registered tool that this turn's rules name as a word (`slimPinSet`, built from the rendered system prompt, the memory/project-map/family guidance it includes, the open-tasks reminder and any custom prompt), so no rule mandates a tool the model would have to search for first;
  - `tool_search` itself.

  Everything else stays reachable through `tool_search`. Config pins add to the set, and config unpins remove non-core entries, as before. On the test fixture that is 16 of 26 tools, and the system prompt drops from 8.5 KB to 5.2 KB.
- **Small profile, goal tracking.** The lean tier has no family guidance, so nothing told the model to call `current_need`, and the memory panel's "current need" and the turn context's goal line stayed empty. The profile adds a one-line rule instead (`currentNeedGuidanceLean`): call it when the user states a new goal, and not on a turn that only gives information. The rule also pins `current_need` (17 of 26 tools on the fixture), and the prompt grows by about 220 bytes. Measured on the twelve-turn scenario: `mimo-v2.6-flash` with the profile forced called `current_need` in 3 of 3 runs (3–4 calls each), but `gemma-4-E4B` never did in 9 small-profile runs (32K and 16K), where the standard profile's mandate got 2 of 6 runs to call it. The rule works on a hosted model and not on the 4B one; the memory panel's current need stays empty there.
- **Small profile, visible.** When `auto` picks the small profile for the primary, the TUI shows a one-time session-start line with the window size and the `"context_profile": "standard"` opt-out (`AgentContextProfileNotice`), and ACP sessions get it as a notice chunk. An explicit `context_profile: "small"` shows nothing, because the user chose it.
- **Small profile, the user's text leads.** A small model reads whatever opens the user message as the task.
  - The one-line `tool_search` policy ("N tools deferred… use tool_search(query)") goes in the system prompt, in either `prompt_layout`, and is not repeated in each turn's block. The line is fixed for the session, because engagement is decided once.
  - The per-turn `<milk-context>` block (project orientation, percepts, goal) follows the user's text instead of preceding it (`turnContextBlockTrailing`, header "The user's message precedes this block"). It stays in that message, so the replay is still append-only, and the reduction ladder's orientation swap matches either end.

  Measured by replaying the turn-1 request of `teamhub-quarter-s` ("Keep these project notes in mind for later… Acknowledge only") against `gemma-4-E4B`, 10 sampling seeds per variant, counting `record_memory` calls:

  | Variant | `record_memory` |
  |---|---|
  | Old standard prompt, 30 tools, block first | 6/10 |
  | Small profile, block first (project orientation only) | 0/10 |
  | Small profile, the block's project_map line removed | 3/10 |
  | Small profile, no block | 10/10 |
  | Small profile, orientation in the system prompt | 10/10 |
  | Small profile, block after the user's text (chosen) | 10/10 |

  In an empty directory, where the only block content was the `tool_search` line, that line in the block gave 3/10 and in the system prompt 10/10. Trailing placement was chosen over the system prompt because orientation, percepts and the goal change per turn, and moving them into the system prompt would rewrite the cached prefix.
- **Window-relative thresholds, every profile.**
  - Outside the small profile, `tool_search_min_savings` defaults to `min(8192, window × 4 / 64)` bytes, so the bar shrinks with the window it competes for. It stays at 8192 for windows of 128K and up.
  - Trail replay hysteresis is `High = min(160 KB, 2/5 of the message budget)` and `Low = min(64 KB, 2/5 of High)`. On a 32K window that is 39 KB / 16 KB; windows of about 136K tokens and up keep the ADR-0112 values. The trails stay append-only between compactions, and the compactions just come sooner.
- **Unservable tools are removed, in every profile** (`Agent.WithUnavailableTools`):
  - `escalate` goes for a primary when the only escalation target is the implicit Claude CLI default and the turn cannot ask for consent (single-prompt mode without a terminal) or cannot find the CLI (`withEscalationUnavailable`). Interactive sessions keep it, since they ask before handing off.
  - `start_workflow` goes when the caller has no workflow host.

  With `escalate` gone, everything that would point to it goes too:
  - the primary role text switches to a solo form that never mentions escalation;
  - the strong loop-recovery reminders lose their "call escalate(reason)" point;
  - recovery never ends in an escalation (`canEscalate`);
  - a repeated prompt is answered locally instead of raising an `EscalationSignal` that would only be refused.

The profile is applied per turn in the runner (`WithContextProfile`, `WithUnavailableTools`), and the cache-warm reshape uses that same per-turn agent. So the idle re-prime builds the request the next turn really sends, with the same tools and the same prompt.

`TestSmallWindowWire` runs five real turns at a 32K window, headless, with memory wired. It checks that:

- the lean prompt carries the memory guidance and never mentions escalation;
- the wire carries the core and memory tools plus `tool_search`, and not `escalate`, `start_workflow`, `web_fetch` or `http_request`;
- every tool the system prompt names that the same setup registers is on the wire;
- the user's text leads its message, and the `tool_search` line is never in a turn's block;
- turn boundaries stay append-only (the ADR-0112 property).

## Consequences

**Measured** (`teamhub-quarter-s`, `gemma-4-E4B` Q4 at 32K, three reps each; r1 is the earlier code, with 39/72 for milk and 37/72 for pi):

| Version | Checks | Tokens/run | Turn-1 notes recorded |
|---|---|---|---|
| r1, earlier code (standard prompt, 30 tools) | 39/72 | 571K | 2/3 |
| r2, small profile, tool_search line in the block | 31/72 | 507K | 0/3 |
| r3, tool_search line in the system prompt | 39/72 (judged 0.535, the highest) | 292K | 0/3 |

The orientation block still led turn 1 in r3. That is why the trailing placement above exists.

**Follow-up, final build** (`f5ace79`, same scenario, three reps per arm; the standard arm sets `context_profile: standard` on the same agent):

| Setup | Small profile | Standard profile |
|---|---|---|
| `gemma-4-E4B` at 32K | 39/72, 464K tokens (an earlier build: 41/72, 388K) | 44/72, 406K |
| `gemma-4-E4B` at 16K | 39/72, 350K | 39/72, 373K |
| `mimo-v2.6-flash` (1M), small forced, 9 reps over three runs | $0.0119 per run, 216/216 | $0.0124, 215/216 |

The profile's measured effects are a smaller first request (about 2.9K tokens against 4.5K) and, through the trailing block, the turn-1 recall in the probe above. We found no quality, token or cost benefit from the rest of it at 32K or 16K on a 4B model, or when forced on a 1M-window hosted model; none of the differences exceed the spread of three runs. The 64K default threshold therefore rests on the first-request size and the probe, not on end-to-end results. Two questions are open: whether a window where the standard prompt and tools do not fit comfortably (under 16K) shows a benefit, and whether the trailing block should also apply to the standard profile (with the standard prompt and the block first, the probe recorded 6/10).

- Before the conversation starts, a small-window model gets a shorter prompt and about half the tool schemas. The cost is one `tool_search` round trip the first time it needs anything else.
- Larger windows change only where a threshold was larger than the window could use:
  - `tool_search` engages on smaller savings under 128K;
  - trails compact sooner under about 136K.

  At 1M (MiMo), every value is the same as before.
- Headless runs with no escalation agent configured no longer offer a tool that could only fail. This removes the confusing "escalation refused" ends that a struggling model could reach.
- `context_profile: standard` restores the earlier behavior for a small window. Explicit `system_prompt_tier`, `tool_search`, `tool_search_min_savings`, `tool_search_stub_cap` and `tool_search_pin` / `tool_search_unpin` still win over the profile.
- The profile is decided from the declared window, not from what is used. A 64K-window agent on a short task gets the small profile anyway. That is deliberate: what goes on the first request is a cache-stable prefix and should not change mid-session.

## Alternatives considered

- **Scale everything continuously with the window** (no profile): the tier and the pin set are discrete choices, so a threshold is needed anyway. One named threshold is easier to document and to override than several hidden ones.
- **A fixed small pin list:** it would drift from the prompt's rules. Deriving the pins from the rendered rules (the same text the model reads) keeps them aligned by construction, and the wire test guards the result.
- **Keep `escalate` and let the consent hook refuse:** the model wastes a call, and a recovery path may end the turn in a refusal instead of an answer.
