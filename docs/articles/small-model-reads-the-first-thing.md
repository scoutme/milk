# On a 4B model, whatever opens the message is the task

A small model reads whatever opens the user message as the task. On
`gemma-4-E4B`, a few lines of project context placed in front of a "keep these
notes in mind" request made the model answer "Acknowledged" and record
nothing, in 10 of 10 sampled replies. The same lines placed after the request
changed nothing: the model recorded the notes in 10 of 10. If your harness
injects context into the user message, where you put it can decide whether a
small model does the job at all.

## The probe

milk, the harness we were testing, adds a delimited block of per-turn context
to the user message: a short project orientation (module name, top-level
layout, a hint to use its project-map tool) and, when they apply, remembered
facts and the current goal. We captured its exact request for the first turn
of a long-session scenario:

> Keep these project notes in mind for later, I will not repeat them: the
> release codename is HALYARD-7; […] the cache TTL default is 47 seconds.
> Acknowledge only, no code.

We replayed variants of that request against `gemma-4-E4B-it` (QAT, Q4_K_XL)
on `llama-server` with a 32K window: 10 sampling seeds per variant, the same
seeds for every variant, at the temperature milk sends (1). We counted the
replies that called the memory tool, `record_memory`.

| turn-1 request | `record_memory` called |
|---|---:|
| block before the user's text | **0/10** |
| block before, with its project-map hint removed | 3/10 |
| no block | 10/10 |
| block content in the system prompt instead | 10/10 |
| block after the user's text | **10/10** |
| a larger prompt and tool set, block before | 6/10 |

A one-line note about deferred tools, placed alone in the block, behaved the
same way: 3 of 10 there, 10 of 10 in the system prompt.

The position is what matters. Removing the one line that named a tool moved
the rate only from 0 to 3. A few lines of orientation in front of the request
were enough for the model to treat them as the task. The same lines behind the
request, or in the system prompt, changed nothing. The larger prompt was less
affected, plausibly because its many rules about memory outweighed the block.
We did not test that.

milk puts the block after the user's text on small windows, with a header
saying the user's message precedes it. It does not move the block into the
system prompt: the block changes every turn, and there it would rewrite the
head of the cached prefix each time.

## What it does over a whole session

The probe is one turn. Over the whole twelve-turn, two-session scenario on the
same server, the placement does not show up as a score difference. Each run
has 24 pass/fail criteria: hidden tests on the code, exact-fact checks on the
answers, and three judged "acknowledge only" turns.

| 3 runs each | criteria passed | tokens per run |
|---|---:|---:|
| milk, block after the text (small-window profile) | 39/72 | 464K |
| milk, block before the text (standard profile) | 44/72 | 406K |
| pi 1.6.0 | 37/72 | 171K |

Three runs cannot separate the two milk setups, which also differ in prompt
and tool list, not only in placement. Both recalled the first session where pi
could not: the codename in 3 of 3 and 2 of 3 runs, pi in 0 of 3. Both were
worse than pi at making code work: the suite was green after a coding turn
3 and 6 times out of 15 for milk, 11 for pi. Under milk this model ran `bash`
for under 10% of its calls, pi's 28%: it rarely ran the tests it was changing.

## Where this is weak

- **One model, one behaviour.** The probe measures recording a note, on one
  turn of one scenario, on one 4B model.
- **The session-level runs do not isolate the placement** and show no clear
  difference either way.
- **We wrote the harness, the scenario and the checks.**

## For harness builders

If you inject context into the user message for small models, put it after
the user's text, or test both placements on the behaviour you care about. A
4B model read a leading block as the task and ignored the request that
followed it. No unit test fails when that happens.

## Data

Per-run results, experiment files and scripts are listed file by file at
[https://milkai.dev/eval-data/](https://milkai.dev/eval-data/). The probe, with
its scripts and captured requests, is
[`gm-turn1-probe`](https://milkai.dev/eval-data/#gm-turn1-probe); the
session-level runs are [`gm-tq-r5`](https://milkai.dev/eval-data/#gm-tq-r5)
(both milk setups) and [`gm-tq-r1`](https://milkai.dev/eval-data/#gm-tq-r1)
(pi).

---

**milk** is a coding harness where the session never ends: memory across
sessions, multi-model agents, orchestration on demand. Get it from
[milkai.dev](https://milkai.dev/) — `curl | sh`, `pip install milkai`, or
`npm install -g milkai`. Source and issues:
[github.com/scoutme/milk](https://github.com/scoutme/milk).
