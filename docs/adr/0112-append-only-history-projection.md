# 112. Append-only history projection — replay turns as they went over the wire

Date: 2026-12-08

Status: Accepted — amended by [ADR-0115](0115-final-reply-reasoning-not-replayed.md): the final reply's reasoning is no longer replayed (it caused fabricated actions; dropping it is cache-neutral). Tool-step reasoning still is.

## Context

A long-session benchmark (eight-turn and 21-turn sessions, `mimo-v2.6-flash`, both harnesses sandboxed the same way) had milk at about 2.9× pi's cost. Almost all of the gap was **uncached input tokens**. milk did not send more tokens than pi in total; it paid full price for far more of them.

A logging proxy between milk and the provider showed where. Inside a turn every request was a pure append of the previous one and hit the cache (90–99%). **At every turn boundary** the first request of the new turn differed from the last request of the old one somewhere in the middle, and got 0 (sometimes 4096) cached tokens. Direct probes of the provider's cache showed why that matters so much: a hit happens only when the new request *extends* a request sent earlier (at roughly 64-token granularity). A request that merely shares a prefix with an earlier one, but diverges further on, gets nothing. So one changed byte in turn 1 makes the provider re-read the whole history at full price on every later turn boundary.

milk rebuilds history from the session on every turn (`buildAgentHistory*`), and that projection differed from what the live loop had sent in three ways:

1. **User messages.** The live loop sends `<milk-context>…</milk-context>` + prompt + reminders (the default stable `prompt_layout`) or the bare prompt (classic). The replay sent `[user to <agent>] ` + the clean prompt. That diverged at message 1 on the first boundary, in both layouts.
2. **Reasoning.** Live assistant messages carry `reasoning_content` (thinking models need it back). The replay dropped it from both trail steps and the final reply.
3. **Trail retention slid every turn.** Only the newest `trailRecentTurns` (2) tool-using turns were expanded. Each new tool-using turn collapsed the oldest expanded one to a manifest, rewriting the middle of the history. The per-result protect window (160 KB newest-first across turns) moved the same way. Capture caps (narration 400 chars, args 2 KB, results 8 KB) sat below the live caps (results 20 KB by default), so a large result replayed differently from how it was sent.

## Decision

**The agent's own turns are replayed exactly as they went over the wire.** Earlier messages are rewritten only at rare, explicit compaction points.

- **`session.Turn.Sent`** stores the user message exactly as the agent sent it, read from the tool loop's message list when it exits (`Agent.TurnSent`), after any mid-turn rewrites. It is empty for multipart (image) messages. When the receiving agent is the one that took the turn (`turnIsOwn`), the replay uses it instead of the labelled `Content`. `Content` stays the clean prompt. Transcripts, exports, other agents' views and the repeated-prompt checks keep reading it, and turns recorded before this change keep the label.
- **`session.TrailStep.Reasoning`** and **`session.Turn.SentReasoning`** keep the reasoning streamed for each tool step and for the final reply. They are replayed as `reasoning_content`, never to other agents (narration stays third-person). A reasoning block over 128 KB (a 40 KB one appeared in an eight-turn probe) is dropped, not cut, because a cut copy would break the match anyway. `--no-reasoning` exports strip both. `Turn.Thinking` stays the display copy.
- **Capture caps sit above the live limits** (args 32 KB, results 64 KB, narration 16 KB) and only catch pathological items. The 256 KB per-turn store budget is unchanged and now also counts narration and reasoning.
- **Trail retention uses hysteresis.** `planTrails` takes trails oldest first and keeps them expanded until their total passes `trailReplayHighBytes` (160 KB, the old protect window). Then the oldest collapse to manifests until the rest fit `trailReplayLowBytes` (64 KB), and the newest `trailRecentTurns` always stay expanded. The per-result keep decision is a property of each trail alone (newest-first up to 160 KB within that trail). So adding a turn leaves every earlier replay byte-identical until a compaction trips. A compaction happens about once per 96 KB of new tool output, not on every turn. Cross-agent narration uses the same plan, so retention parity (escalation-context-parity analysis) is kept.

`TestNextTurnRequestExtendsPreviousTurnRequest` runs five real turns of a local agent against a scripted server that streams reasoning, in both layouts. It checks that each turn's first request starts with every message of the previous turn's last request, followed by that turn's final reply with its reasoning. On the code before this change it fails at message 1 on the first boundary. `TestReplayTrails_AppendOnlyBetweenCompactions` pins that, over 40 turns, earlier replays change only on the few turns that compact.

## Consequences

**Measured** (same eight-turn probe through a logging proxy, `mimo-v2.6-flash`, one run each). Before: 56 requests, 81.5% of prompt tokens cached, 151K uncached. Every turn boundary diverged (0 or 4096 cached tokens on the first request of a turn). After: 41 requests, 92.0% cached, 52K uncached, about a third. Every turn boundary was a pure append, except one step whose 40 KB of reasoning was over the then-32 KB cap (hence 128 KB) and the scenario's deliberate new session. The request count differs because the model took different paths; the benchmark comparison against pi is a separate measurement.

- Turn boundaries become cache hits on extend-only caches (MiMo) and stay longer prefix hits on block-prefix caches (Anthropic, OpenAI). The idle cache re-prime (`cache_warming`, #471) is built by the same projection, so it now re-primes a prefix the next turn really sends.
- **History carries each turn's old `<milk-context>` block**, typically a few hundred bytes to a few KB. It is what the model saw on that turn. It costs cache-read price, not full price, and it is counted by the message-budget trim like any other history. Old goal/percept blocks stay visible as past context; the current block always leads the newest message.
- **Session files grow** by the stored reasoning and the larger trail caps, still bounded by the per-turn store budget.
- **Breaks that remain, by design or for now:**
  - Compaction points (hysteresis trip, message-budget trim, context-reduction ladder).
  - Results cleared by the 256 KB store budget.
  - Loop nudges and steered input injected mid-turn. The trail does not record them, so a turn that had one replays without it.
  - Multipart user messages.
  - Provider-side misses on pure appends (seen in the probe: a few appends got 0 cached tokens with nothing changed on our side).
  Each costs at most one boundary.

## Alternatives considered

- **Move the context block out of the user message** (system prompt, trailing message): anything per-turn that is not at the very end of the request rewrites the middle next turn. Keeping the block where it was sent is the only append-only placement.
- **Strip `reasoning_content` from the live loop instead:** reasoning models need it within a turn (DeepSeek-style tool calling rejects or degrades without it), and MiMo-Code sends it back on every assistant message.
- **A stored compaction watermark** instead of a deterministic plan: equivalent in effect, but adds session state that can drift from the trails it describes. Recomputing from the trails is stable and needs no migration.
