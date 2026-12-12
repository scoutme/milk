# Keeping a prompt cache warm: when it pays and when it doesn't

Providers cache the prefix of your request and bill cache reads at a fraction
of fresh input, but only for a few minutes. If you walk away from a coding
session and come back later, you pay full price to rebuild a prefix you
already paid for. We built a feature that keeps the prefix hot while you're
idle and measured it on two providers. On a provider with a 5-minute cache, a
return after 10 idle minutes cost **about 3× less** with it. On the other, the
cache outlived every gap we tried, so warming had nothing to buy. This post
gives the cost model, the evidence and the cases where warming costs you
money.

## The problem

On Anthropic-style APIs the first request writes the prefix (system prompt,
tool schemas, history) at **1.25×** the base input price, and later requests
that share it read it at **0.1×**. Each hit refreshes the entry, which expires
a fixed time after its last use. On AWS Bedrock with Claude Haiku the usage
response states that TTL as `"5m"`; in our probes a prefix still hit at
4 min 58 s and missed at 7 min.

A coding session has long pauses: reviewing a diff, running tests, lunch.
Past five minutes the next turn misses, and the whole prefix is re-written at
1.25× instead of read at 0.1×.

## The mechanism: idle re-prime

Four minutes after a turn settles, milk replays the exact prefix the next turn
will send, with `max_tokens: 1`. The replay is built by the same code that
builds the next turn's request, and a regression test compares its bytes with
the real next request. It reads the prefix from cache, costs almost nothing
and resets the TTL. It re-arms every four minutes while you stay idle, stops
after 30 minutes and cancels the moment you type. The pattern follows pi's
`cache-warmer.ts`. It is config-gated (`cache_warming: off|auto`) and **off by
default**.

## A cost model: warming is a bet on how long you're away

Let P be the prefix size in base-input tokens. Without warming, a return after
the TTL has expired costs 1.25P. With warming, each idle re-arm costs 0.1P and
the return reads at 0.1P. With a 5-minute TTL, re-arms every 4 minutes and the
30-minute cap (derived from the multipliers, not measured):

| idle gap before you return | unwarmed | warmed | verdict |
|---|---:|---:|---|
| 3 min (inside the TTL) | 0.1P | 0.1P | no difference |
| 4.5 min | 0.1P | 0.2P | warming costs extra |
| 6 min | 1.25P | 0.2P | 6× cheaper |
| 10 min | 1.25P | 0.3P | 4.2× cheaper |
| 20 min | 1.25P | 0.6P | 2.1× cheaper |
| 30 min | 1.25P | 0.8P | 1.6× cheaper |
| 40 min (chain stopped at 28) | 1.25P | 1.95P | warming costs 56% more |

Warming wins for returns between roughly five and thirty minutes, most at the
short end, and loses if you come back inside the TTL or after the chain has
ended.

## Evidence on Bedrock (Claude Haiku 5.5, 5-minute TTL)

Two real milk sessions, run one after the other, identical except for
`cache_warming`: one turn, 10 minutes idle, one more turn. Each turn made two
model requests, because the first prompt triggered a tool call. Token deltas
on the **return turn**:

| return turn | `off` | `auto` |
|---|---:|---:|
| cache read | 8,753 | 17,103 |
| cache write | 8,846 | 495 |

Unwarmed, the return re-wrote the whole ~8.3K-token prefix. Warmed, both of
its requests read it and wrote only the new tail. In input-equivalents (write
×1.25, read ×0.1) that is about **11,900 unwarmed against 4,000 warmed**,
including the two idle re-arms (about 850 each): 3.0× cheaper, a little under
the model's 4.2×, because the return turn's second request reads the prefix
in both arms. The re-arms read 8,346 and 8,349 tokens of an 8,356-token
prompt: the replay primes the prefix the next turn actually consumes.

## Evidence on MiMo: the cache outlives the gaps

On MiMo (`api.xiaomimimo.com`) we sent one turn, waited, and sent a second,
from one-shot processes that exit between turns, so nothing warms the cache.
Turn 1 carried about 3.5K tokens of random filler unique to each probe, on top
of a ~4.5K-token prefix the probes share:

| idle gap | turn 1 prompt | turn 2 cached | turn 2 uncached |
|---|---:|---:|---:|
| 3 min | 8,002 | 7,936 | 186 |
| 12 min | 7,953 | 7,936 | 145 |
| 20 min | 7,983 | 7,936 | 328 |
| 30 min | 7,997 | 7,936 | 337 |

Every return read about 99% of turn 1's prompt (cached counts move in 64-token
blocks), more than the shared prefix: the session's own history survived
30 minutes idle with no warming. We did not test longer gaps; warming stops at
30 minutes anyway.

## When to turn it on

- Your provider's cache TTL is short (about five minutes) and your idle gaps
  fall between five and thirty minutes.
- Your prefix is large. Savings scale with P; each re-arm costs a flat 0.1P.
- Not when your provider's cache outlives your gaps (as on MiMo), you return
  within the TTL, or your breaks run past half an hour.
- A provider's longer TTL at a higher write price is the other answer to the
  same problem.

## Caveats

- One paired run on Bedrock (one session per arm) and one run per gap on
  MiMo. The cost table is a model.
- The claim is about cost. We saw no clear latency difference at these sizes.
- One Bedrock model and one other provider. Other short-TTL providers should
  behave like Bedrock; we have not tested them.

## Data

Per-run results, experiment files and scripts are listed file by file at
[https://milkai.dev/eval-data/](https://milkai.dev/eval-data/). The Bedrock run
(script, log and token snapshots) is
[`bedrock-warm-eval-current`](https://milkai.dev/eval-data/#bedrock-warm-eval-current),
and the MiMo probe (script and per-gap snapshots) is
[`mimo-idle-current`](https://milkai.dev/eval-data/#mimo-idle-current).

---

**milk** is a coding harness where the session never ends: memory across
sessions, multi-model agents, orchestration on demand. Get it from
[milkai.dev](https://milkai.dev/) - `curl | sh`, `pip install milkai`, or
`npm install -g milkai`. Source and issues:
[github.com/scoutme/milk](https://github.com/scoutme/milk).
