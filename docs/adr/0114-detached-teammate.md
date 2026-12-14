# 114. Detached teammate — spawn a second milk instance from a workflow step

Date: 2026-12-14

Status: Accepted

## Context

A milk workflow sometimes needs a second pair of hands on a sub-task — investigate a hazy area, draft a report — and the obvious asks were rejected: a new tool schema reopens the "busy-queue or fork" design space, a daemon or peer-messaging layer is a second coordination subsystem, and background *agents* (ADR-0043) are threads of the same instance, not independent processes. What already exists and works: single-prompt mode (`milk "<prompt>" --output-format stream-json`), the detached-process pattern for the inference server (`cmd/milk/serverproc.go`), the session state dir for artifacts, and the workflow interpreter's leaf-stage aggregation (`save_as` + checkpoint trace). The 15× cost finding means any second instance must be cost-honest by construction.

## Decision

**A workflow stage kind `detached:` spawns a second milk instance as a tracked, detached OS process and folds its result into the run through the existing aggregation.**

- **Trigger is the workflow, not a tool.** The stage's YAML shape is `- id: x` + a `detached:` block (`prompt`, optional `agent`, `budget_turns`, `timeout`); a block with no `kind:` implies `kind: detached`. Validation rejects `role`/`verdict` on it (v1) and unparsable timeouts at load time.
- **Sync-in-workflow, detached-as-process (v1).** The step blocks the run — simplest semantics, no new scheduling — but the child is exec'd into its own process group (Setpgid, mirroring `serverproc.go`), so it survives a parent crash. The parent reads the result from the inbox file, not the pipe, which is what makes the seam survive that crash. Parent crash → child keeps running; orphan cleanup is out of scope, the `.pid` file is the triage handle. Async/future-step parallelism can layer on later without changing the contract.
- **Spawn.** `os.Executable()` runs `milk "<contract>" --output-format stream-json [--agent X] --turn-timeout <step timeout>` with stdout → `<state-dir>/teammates/<jobid>.jsonl`, stderr → `.log`, PID → `.pid`; cwd inherited (the workflow's directory), `MILK_CONFIG_ROOT` inherited (cmd/milk exports it for child processes).
- **Delegation contract, not a raw string.** The child prompt = rendered objective (same template vars as `agent_turn`) + "end your reply with the result in one paragraph the caller can paste" + "work only in this directory; do not commit; stop when done or when the budget is reached" + the `budget_turns` stop-after-N line. ~6 lines.
- **Budget.** milk's one-shot CLI has no turn-limit flag, so `budget_turns` is an instruction line; the child still inherits existing config caps (`max_tool_iterations`, `limits.turn_deadline_secs`) and gets `--turn-timeout` equal to the step's wall clock (default 10m, field `timeout`), with the parent's process-group kill as the backstop.
- **Inbox = artifact, cost on the transcript.** The step parses the terminal `result` event (`usage`, falling back to summed `model_usage`) → `save_as` value + a transcript/log line `teammate cost: N tokens`. Crash (non-zero exit / missing result event / `is_error`) fails the step naming the exit code; timeout kills the process group.

## Alternatives considered

- **Background agent / fork of the same instance** (ADR-0043): in-process, not crash-isolated, shares the instance's session machinery — not a teammate.
- **Tool schema (`spawn_teammate`)**: puts orchestration in the model's hands and reopens the busy-queue/fork design space; workflow-first keeps semantics in files.
- **Async step (spawn now, collect later)**: better wall-clock use but introduces partial-failure ordering questions the checkpoint trace doesn't model; deferred until the sync form has soaked.
