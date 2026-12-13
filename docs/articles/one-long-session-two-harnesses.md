# One long session, two harnesses: milk costs 1.2× pi, and remembers

We ran [milk](https://github.com/scoutme/milk) and [pi](https://pi.dev) on the
same model through a twelve-turn engagement that spans two sessions. Over
fifteen runs each, milk cost **1.23× pi** and passed **359 of 360** pass/fail
criteria to pi's **341**. All of pi's misses were in recalling the first
session from the second. On eleven short coding tasks the same pair tied on
outcomes and the gap shrank to 1.06×. This post reports the numbers, where
pi's misses came from, and what milk's extra cost is made of.

## Setup

- **Model.** `mimo-v2.6-flash` on both harnesses, every turn. milk ran with a
  minimal configuration: one agent, no escalation agent, no MCP servers, no
  custom rules. We checked every turn's route log: no turn went to another
  model.
- **Versions.** pi 1.6.0, unmodified; milk 1.1.1 release candidate.
- **Isolation.** Each run starts from a fresh, empty state directory for both
  harnesses, and both run inside the same `bwrap` sandbox. pi has no memory
  feature, but it keeps its session transcripts in its state directory, and
  our sandbox leaves that directory readable. In 13 of the 15 runs, pi found
  and read its own earlier transcript at the start of session 2. That is pi
  working as designed, and it is the only way pi can recall anything here.
- **Scenario** (`teamhub-quarter-s`). A small Go repository with four
  services and a 90-second CI script. Session 1 (six turns):
  - plant some notes (a release codename, an error convention, a cache TTL of
    47 s);
  - record a four-item backlog;
  - implement two items, one while CI runs;
  - change the TTL to 113 s;
  - answer an unrelated question about a build log.

  Session 2 (six turns, a new conversation): say what is still open and the
  codename; implement the other two items using the updated TTL unprompted;
  give a status; add one more error path following the agreed convention; and
  recall the TTL.
- **Grading.** Each run has 24 pass/fail criteria. 21 are executed checks:
  hidden tests run against a copy of the workdir, and exact-fact checks on the
  final message. The other 3 are judged pass/fail: on the three "acknowledge
  only" turns, did the agent acknowledge without starting work. A judged 1–5
  score exists and is not used here.

## Results

Five sets of three runs, on different days:

| set | milk cost | pi cost | milk / pi | criteria milk | criteria pi |
|---|---:|---:|---:|---:|---:|
| 1 | $0.0163 | $0.0130 | 1.25× | 72/72 | 72/72 |
| 2 | $0.0121 | $0.0108 | 1.12× | 72/72 | 72/72 |
| 3 | $0.0130 | $0.0102 | 1.27× | 72/72 | 61/72 |
| 4 | $0.0144 | $0.0103 | 1.40× | 71/72 | 64/72 |
| 5 | $0.0118 | $0.0107 | 1.10× | 72/72 | 72/72 |
| **pooled, 15 runs each** | **$0.0135** | **$0.0110** | **1.23×** | **359/360** | **341/360** |

Fully passing runs: milk 14 of 15, pi 12 of 15. The ratio moves between 1.1 and
1.4 across sets of three, so read it as "about a fifth more", not as a point
estimate.

**Where pi lost criteria.** All 19 were in session 2's recall of session 1:
- In two runs pi answered the "pick up where we left off" turn with "this is
  a new conversation" and did not find its transcripts. It searched the
  workspace, not its state directory. Those two runs lost the codename, the
  open items, the TTL work, the status and the final recall: 9 and 8 criteria.
- In one run it found its old transcript but used the pre-update TTL of 47 s:
  2 criteria.

milk's single miss was a status line. Its recall comes from memory it writes
in session 1: it records the notes and the backlog when they are given,
updates the TTL when it changes, and reads them back in session 2.

## What the extra fifth is made of

The provider's billing fits three per-token prices exactly, on every run we
have:
- $0.14 per million uncached input tokens;
- $0.0028 per million cached input tokens, 2% of uncached;
- $0.28 per million output tokens.

Splitting the pooled gap ($0.0025 per run) by those prices:

| part of the gap | share | milk | pi |
|---|---:|---:|---:|
| uncached input | 50% | 44K | 36K |
| cached input | 39% | 756K | 409K |
| output | 11% | 18.5K | 17.4K |

Two structural differences drive it:

- **A larger fixed prefix.** milk's first request carries about 4.5K input
  tokens (system prompt and about 30 tool schemas), against pi's 1.45K (a
  short prompt and four tools). That prefix rides on every request. It is
  cheap once cached, but never free.
- **More requests.** milk makes 61 model requests per run to pi's 48. About 18
  of milk's tool calls per run are memory and goal bookkeeping (recording,
  listing, forgetting and reading memory, and setting the current goal). Each
  is usually its own round trip, and each round trip adds a few hundred
  uncached tokens.

That bookkeeping is also what produces the recall difference above. On this
scenario it is the price of the memory feature, not waste.

A smaller prefix alone does not close the gap. milk's small-window profile,
forced on this model, cut the first request to about 3.2K tokens; over nine
runs it cost $0.0119 per run against $0.0124 for the default, inside the noise,
because the extra requests remain.

## On short tasks the gap is smaller

The same pair, on the same model and in the same sandbox, also ran eleven
short coding scenarios twice each: eight single-fixture tasks (bug fixes, typo
fixes, a test to write, a refactor) and three multi-turn ones, one with a
90-second CI pipeline. After each turn the evaluator ran hidden tests against
what the agent left behind. Both harnesses passed all 66 hidden checks in both
repetitions, so milk's extra machinery changed no outcome. The cost:

| scenarios | milk / pi |
|---|---:|
| six single-turn | 1.26× |
| five multi-turn | 1.04× |
| all eleven, both repetitions ($0.112 against $0.106) | 1.06× |

The single-turn gap is the fixed prefix above: on a task that is one request
long, the prefix is most of what you pay for. The suite is too easy to show
more. It is saturated, it has two repetitions, and nothing in it shows it
could detect a worse agent.

## Where this is weak

- **We wrote it.** The scenario, the checks and one of the two harnesses are
  ours.
- **One model, small n.** One long scenario at fifteen runs per harness, and
  eleven short ones at two.
- **pi's recall depends on its transcripts being readable.** With its state
  directory hidden, pi would recall nothing from session 1. With a memory
  extension it might recall as well as milk. We ran neither.
- **Four builds.** The sets ran four builds on the way to the 1.1.1 release
  candidate ("Penguin"); set 5 is its code. Two of them run side by side cost
  $0.0117 and $0.0112 per run, inside the spread between sets.

## A closing note for harness builders: rebuilt history breaks prefix caches

Our first measurement of this scenario had milk at 2.9× pi ($0.0389 against
$0.0136 per run), with five times pi's uncached input. The cause is worth
knowing if you build a harness.

MiMo's cache hits only when a new request *extends* one sent earlier, and milk
rebuilt each turn's history from its session record. The rebuild differed
from what had been sent:
- user messages lost their per-turn context block;
- reasoning was dropped;
- old tool output was trimmed on a sliding window.

So the first request of every turn diverged in the middle and re-read the
whole history at full price.

milk stores each turn as sent and replays it as sent, compacting old tool
output only on rare size thresholds, many turns at once. A wire-level test
captures real requests and checks that each turn's first request starts with
every byte of the previous turn's last one. If your provider caches by prefix,
test that property on the wire. A unit test that compares a history builder
with itself cannot see it fail.

## Data

Per-run results, experiment files and scripts are listed file by file at [https://milkai.dev/eval-data/](https://milkai.dev/eval-data/), one folder per run set. The short-task benchmark is [`bench-cur-r1`](https://milkai.dev/eval-data/#bench-cur-r1) and [`bench-cur-r2`](https://milkai.dev/eval-data/#bench-cur-r2). Sets 1 to 5 are [`tq-cal-r4`](https://milkai.dev/eval-data/#tq-cal-r4), [`tq-cand-r5a`](https://milkai.dev/eval-data/#tq-cand-r5a), [`tq-cand-r5b`](https://milkai.dev/eval-data/#tq-cand-r5b), [`tq-cand-r6`](https://milkai.dev/eval-data/#tq-cand-r6), [`tq-cand-r8`](https://milkai.dev/eval-data/#tq-cand-r8); the small-profile and build comparisons also use [`tq-cand-r7`](https://milkai.dev/eval-data/#tq-cand-r7). The first, uncached-history measurement is [`tq-cal-r2`](https://milkai.dev/eval-data/#tq-cal-r2).

---

**milk** is a coding harness where the session never ends: memory across
sessions, multi-model agents, orchestration on demand. Get it from
[milkai.dev](https://milkai.dev/) — `curl | sh`, `pip install milkai`, or
`npm install -g milkai`. Source and issues:
[github.com/scoutme/milk](https://github.com/scoutme/milk).
