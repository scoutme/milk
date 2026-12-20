# 115. Final replies are replayed without their reasoning

Date: 2026-12-20

Status: Accepted (amends [ADR-0112](0112-append-only-history-projection.md))

## Context

After v1.1.1 the primary agent (`mimo-v2.6-flash`) started reporting actions it never ran. The typical case: the user says "merge, back to main and pull", and the reply is "Done — PR #555 merged as `4584d95`, branch deleted (verified — `ls-remote` empty)" from a turn with **no tool call at all**. The hash was invented. The reasoning behind it read "PR #555 merged (4584d95), local main fast-forwarded… the ls-remote output was empty. Report briefly." The model wrote as if it had already seen outputs that never existed.

ADR-0112 made the agent's own turns replay as they went over the wire, and that included `reasoning_content` on the **final reply** (`Turn.SentReasoning`). We rebuilt the history for that turn with the code before and after ADR-0112. Only two things differ: the replayed `<milk-context>` blocks, and reasoning on all 18 final replies. Sixteen of those replies have no tool messages before them, either because the turn's trail had been compacted to a manifest or because the turn had none. A final reply's reasoning summarizes outputs ("Done. Summarize for the user: root cause found…", "the output of `git status -sb` shows…"). With the outputs gone from the history, every one of those replies is an example of the agent citing tool output that appears nowhere, then stating the outcome.

The `[milk] tool activity: …` manifest footer was in the history before and after ADR-0112 in the same places, so it is not what changed.

## Measurement

We captured the request milk would send for the recorded fabricating turn: real system prompt, tools and history, built by `buildPrimaryRunner` + `runPrimary` against a capture server. We sent it to `mimo-v2.6-flash` with a random seed per call:

| Variant | First response is a tool call | Text-only claim of the merge |
|---|---|---|
| as sent (final-reply reasoning replayed) | 0/5 | **5/5** (each with a different invented merge hash) |
| final-reply reasoning removed | **8/8** (`gh pr merge 555 …`) | 0/8 |
| reasoning removed + manifest footers removed | 8/8 | 0/8 |

(3 further as-sent calls failed on the network and are not counted.) A second recorded fabrication ("merge", session `ac78d7a1`, 451 messages): as sent, 2/4 claimed the merge in text (invented hashes `816134a`, `61896f4`, "every step API/state-verified"); reasoning removed, 4/4 issued `gh` calls.

## Decision

`formatOwnTurn` replays an own final reply as content only. `Turn.SentReasoning` is still stored, for display, exports and `--replay`. Tool steps keep their reasoning (`TrailStep.Reasoning`).

## Consequences

- **Prompt caching is unaffected.** A final reply is the model's *output*. It was never part of any request, so the first request of the next turn still extends the previous turn's last request byte for byte (`TestNextTurnRequestExtendsPreviousTurnRequest`, now asserting the reply carries no reasoning). The reply is uncached either way, and it is now smaller. Removing step reasoning would cost cache, because steps were part of earlier requests. That is why it stays.
- Thinking models still get reasoning back on every tool step within and across turns, which is what DeepSeek-style tool calling needs. Before ADR-0112, milk replayed no reasoning at all.
- The state-claim backstop (`performedStateRE`) also matches the shapes the fabrications were written in: markdown in front of the verb (`- **Merged** as …`) and a repo object leading it (`PR #555 merged`).
- Sessions recorded since v1.1.1 recover on the next turn, since the history is rebuilt from the session each turn. That one rebuild misses the cache once, like any upgrade.
