# Hybrid workflow: cloud orchestration with local execution (agent-as-tool)

> **Status: IMPLEMENTED as configuration** (2026-12-28). No engine code was
> required — the pattern is built from existing milk primitives: agent-as-tool,
> an agent `prompt_file` for delegation rules, and the `/workflow` pipeline
> engine. One supporting code fix shipped separately: `prompt_file` `~`
> expansion (`fix(agentprompt)`, PR #589). This doc records the need, the
> options considered, and the setup that was adopted.

This doc answers: *how do we keep high-level reasoning and review in a strong
cloud model while pushing token-heavy, well-scoped execution to a free local
inference server — without inverting milk's primary/escalation roles and
without polluting the primary's context window?*

## 1. Need

The primary agent (`mimo-local`, cloud) handles every turn of the main
conversation: planning, review, architecture. Several classes of work are a
poor fit for it:

- **Token-expensive exploration** — reading dozens of files, running test
  suites, grepping the repo. The raw output would be digested inside the
  cloud model's context window, pushing out conversation history and costing
  API tokens per page.
- **Mechanical execution** — applying an approved plan file by file, writing
  boilerplate, unit tests, fixing lint/build errors. High volume, low
  judgement; ideal for a fast local model, wasteful to pay a cloud rate for.
- **Verbose intermediates** — test logs, compiler output, research dumps.
  They belong in a worker's context, with only a distilled summary returned.

The local machine runs an inference server (`local-lan`, milkai-coder,
~262k context, no API cost) that is well suited to this role — but it must be
reached **without** disturbing milk's routing model: primary stays primary,
escalation stays escalation, `/escalate` semantics untouched.

## 2. Options considered

| Option | Verdict |
|---|---|
| Invert roles via `/escalate` — local model as primary, cloud as escalation | **Rejected.** Breaks the routing contract: escalation means "stronger/slower on demand", not "the default executor". Sticky escalation and availability fallback would misbehave. |
| Agent-as-tool: cloud primary invokes the local agent as a tool | **Chosen for freeform work.** Delegation stays inside the primary's turn; the worker's context is invisible except its return value. |
| Sequential `/workflow` pipeline with fixed stage roles | **Chosen for repeatable runs.** Same split, but scripted: plan → execute → review with typed stage outputs. |

Both chosen options compose: agent-as-tool for conversational delegation,
the workflow for the repeatable version of the same pattern.

## 3. Architecture

```
user ──► mimo-local (cloud, primary)          ── reasoning, plan, review
              │  agent_local_lan tool / spawn_background_agent
              ▼
         local-lan (LAN server, ~262k ctx)    ── exploration, execution, tests
              │
              └── returns: summary / diff / pass-fail only
```

Principles:

- **Context hygiene** — the worker digests raw files and logs in its own
  window; the primary receives only the distilled result.
- **Zero API waste on mechanical work** — high-volume tasks run on the local
  GPU at no API cost.
- **One-way delegation** — the primary reaches *down* to the worker; no agent
  exposes a tool back up or sideways.

## 4. Configuration as implemented

**Agents** (global `~/.milk/config.json`):

- `mimo-local` — cloud primary (unchanged), plus:
  - `tools: [{ agent: "local-lan", description: … }]` — the delegation tool
    with usage rules embedded in the description (see §5).
  - `prompt_file: ~/.milk/prompts/hybrid-orchestrator.md` — the standing
    delegation rules (see §5).
- `local-lan` — the execution worker: LAN endpoint, 262144-token context.
- `mimo-pro-local` — escalation, untouched.

**Why `prompt_file` instead of `AGENTS.md`**: an `AGENTS.md` in this repo
would *shadow* `CLAUDE.md` (first `AGENTS.md` wins; `CLAUDE.md` is only the
fallback), silently dropping all existing project conventions. `prompt_file`
is prepended to the agent's system prompt globally instead. The `~/` form in
`prompt_file` works because of the tilde-expansion fix in PR #589.

**Artifacts**:

- `~/.milk/prompts/hybrid-orchestrator.md` — delegation rules (§5)
- `~/.milk/workflows/hybrid-feature.yaml` — pipeline (§6)

## 5. Delegation rules (what the primary delegates vs. keeps)

Encoded in the `prompt_file` and mirrored in the tool description:

- **Exploration → worker**: before proposing changes, delegate the hunt for
  relevant files, function signatures and dependencies; ask for distilled
  findings, not raw file dumps. Scope test first: delegate when the scope is
  broad or unknown — if you can already name every file you would read, read
  them yourself instead.
- **Execution → worker**: once a plan is agreed, hand over atomic tasks —
  one file or module at a time — stating goal, exact input, expected output
  and the verifying test command. Never an open-ended multi-file refactor
  (a local model loses the thread on those).
- **Verification → worker**: it runs tests and linters; it returns only the
  errors or the final pass/fail verdict, never full logs.
- **Primary keeps**: planning, design decisions, architecture fit, security
  review, reading the final diff before declaring done, and anything
  ambiguous (clarify with the user first).
- **Long work → background**: for results not needed immediately, fork via
  `spawn_background_agent` instead of blocking the turn — same scope test
  applies, and never fork *and* run the same investigation yourself: one lane
  or the other, never both (two agents paying for the same answer is the
  waste this split exists to avoid).

Every worker request must be **self-contained** (goal, paths, constraints,
what was already tried) — the peer has no memory of the conversation.

## 6. Repeatable pipeline (`/workflow hybrid-feature`)

Three stages, roles bound at launch time (milk's engine uses `roles:` +
`stages:` with `kind: agent_turn`; the file is agent-agnostic):

1. **plan** (orchestrator) — analyze the request, identify affected files,
   produce an atomic checklist; save as `plan`.
2. **execute** (worker) — apply the checklist file by file, write/update
   tests, run the suite, fix compile/lint errors; receives `{{.plan}}`,
   saves the change summary as `summary`.
3. **review** (orchestrator) — receives `{{.plan}}` and `{{.summary}}`,
   reviews the resulting diff and test outcome for architecture fit, edge
   cases and security; applies only critical touch-ups itself.

Run with:

```
/workflow hybrid-feature <task> --architect mimo-local --worker local-lan --reviewer mimo-local
```

## 7. Trade-offs and cautions

- **Task granularity** — the local worker performs best with tightly scoped
  instructions ("change function X in auth.ts and run the tests"). An open
  15-file refactoring makes it lose the thread; keep those with the primary
  or split them first.
- **Concurrency / VRAM** — parallel background workers queue on the local
  server unless it has parallel slots (vLLM/llama.cpp scheduling); queued
  requests slow the whole orchestration.
- **Single source of truth for config** — a project-local `.milk/config.json`
  shadows global fields per-agent; duplicated `agents` arrays go stale and
  silently override global edits (this bit the setup once: the worker's URL
  stayed stale in a local copy). Keep project-local config minimal or absent.
- **The worker is stateless** — no conversation memory; every task repeats
  its context. This is a feature for reproducibility, a cost for iterative
  sessions: pass learnings forward explicitly in the next request.

## 8. Status

- Agent-as-tool binding, delegation rules and pipeline file: **live**.
- Verified end-to-end: primary invoked the worker through the tool, worker
  returned a correct distilled summary under a read-only constraint.
- Supporting fix shipped: `prompt_file` `~` expansion (PR #589, merged).
