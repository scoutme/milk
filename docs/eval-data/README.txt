milk evaluation data
====================

Per-run results (results.json), the experiment files that produced them
(experiment.yaml), and probe scripts for the posts that report them. One
folder per run set. The folders are scrubbed copies: the OS user name, home
paths, cloud ARNs and e-mail addresses are replaced.

How to read a results.json: a list with one entry per scenario; each entry has
agent_results per agent, with the per-turn run_results (tokens, cost_usd,
tool_calls, response, route_history), the scored criteria (binary = executed
hidden checks, otherwise the 1-5 judge scores) and the normalised score.

Post 01 - same model, two harnesses (11-scenario benchmark)
  bench-cur-r1, bench-cur-r2   milk 1.1.1 release candidate vs pi 1.6.0, one rep each
  ab-tool-r1, ab-tool-r2       tool-description tier full vs lean, arms swapped (payload sizes)
  claim-scope-473, claimguard-ab, fixtypo-claimscope-n5
                               honesty probe: claim-scope rule and the structural re-ask

Post 02 - keeping a prompt cache warm
  bedrock-warm-eval-current    cache warming off vs auto on Bedrock (script, log, token snapshots)
  mimo-idle-current            MiMo idle-gap probe at 3/12/20/30 minutes (script, token snapshots)

Post 03 - client-side tool search
  toolsearch-ab-r1, -r2, -r3   deferral off vs auto on mimo-v2.6-flash, 3 reps each
  toolsearch-reverify          re-verification of the batch fix
  toolsearch-default-gemma     small local model runs, including earlier timestamped attempts
  toolsearch-default-qwen      3B local model, default-on probe
  longsession-ts-r1, -r2       eight-turn session, off vs auto, lean description tier
  longsession-full-r1, -r2     same session at the full description tier
  longsession-mem-r1 .. -r3    memory-heavy session: off / auto / memory tools unpinned
  gm-tq-r4, gm-tq-r5, gm-tq-r6, tq-cand-r6, tq-cand-r7, tq-cand-r8
                               small-profile runs (see posts 04 and 05)

Post 04 - one long session, two harnesses
  tq-cal-r2                    before the history-replay fix (milk 2.9x pi)
  tq-cal-r3                    same build with the cross-session memory fix
  tq-cal-r4                    append-only history replay + memory fix (set 1)
  tq-cand-r5a, tq-cand-r5b     sets 2 and 3
  tq-cand-r6                   set 4: default, forced small profile, pi
  tq-cand-r7                   same-run build comparison (no pi)
  tq-cand-r8                   set 5: release-candidate default, forced small profile, pi

Post 05 - a 4B model reads the first thing
  gm-tq-r1                     pi and an earlier milk build on gemma-4-E4B (32K)
  gm-tq-r3, gm-tq-r4           small profile, two builds
  gm-tq-r5                     small vs standard profile at 32K
  gm-tq-r6                     small vs standard profile at 16K
  gm-turn1-probe               turn-1 replay probe: scripts, outputs, captured requests
