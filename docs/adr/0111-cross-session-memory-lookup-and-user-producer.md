# 111. Cross-session memory lookup and user-stated producer

Date: 2026-12-08

Status: Accepted

## Context

A long-session benchmark (`teamhub-quarter-s`, flash model, three repetitions) asked milk to "keep track of" a four-item backlog and a TTL, then in a **new session** to report what was open and to apply the updated TTL. In 2 of 3 runs the new session said "I couldn't find a backlog" (one run also quoted the stale TTL). The agent *had* recorded the backlog in session 1 in all three runs. What differed was the `producer` it passed to `record_memory`:

- `producer: "user"` → W 0.9, graduates to `global.json` at the next consolidation (ADR-0016, ADR-0020): visible to later sessions.
- omitted / `primary` → W 0.7, stays in the session file (ADR-0016: "session-scoped by default"). `get_memory` searched global plus **its own** session file only, so the fact was unreachable from the next session and the lookup answered "(no relevant memories found)".

The design intent (ADR-0020) is that user-stated facts take the `user` path, but nothing guaranteed it: the field is optional and the model decides. Comparison with other harnesses: the MiMo-Code `memory` tool searches global, project and session scopes by default and tells the model that "0 results does NOT mean it was never recorded; widen scope progressively"; pi's coding agent ships no memory at all (sessions are files, `--continue`/`--resume`), so persistence is left to the user's own files.

## Decision

**`get_memory` looks across sessions.** It searches global, this session, and the live session files of the same project (sessions registered for the same working directory; other projects' sessions share the store directory and are excluded). Hits from another session are labelled `[0.70 · other session]`: real recorded memory, not yet corroborated or promoted. Sibling files are re-read per call (a model-invoked lookup, never per-turn) and a broken sibling never blocks the lookup. Recall injection, `list_memory` and the memory panel keep the loaded pool (ADR-0016's rule that cold sessions are not worth injecting stands); only the explicit lookup widens, as `forget_memory` and `/memory show` already did.

**An explicit remember request forces `producer: "user"`.** When the turn's user prompt asks to retain something ("remember…", "keep these notes in mind", "keep track of…", "don't forget…", "from now on…", "for later", "update to the notes", and a few Italian forms), every `record_memory` call of that turn is rewritten to `producer: "user"` whatever the model passed. A fact the user asked to be kept is user-stated by definition. Detection is a wording heuristic (`memory.UserAskedToRemember`): a miss leaves the model's own choice in force; a false positive stores one extra percept as user-stated.

**Tool contract text.** `record_memory`'s `producer` description now says that omitted means the agent's own inference, which later sessions only see once corroborated; `get_memory` documents the cross-session scope and that an empty result means "no keyword match", not "never recorded".

## Alternatives considered

- **Promote every percept to global at record time**: rejected — defeats ADR-0016's noise filter; the failure was visibility of *lookups*, and of user-stated facts, not of inferences.
- **Widen `list_memory` and recall injection too**: not done here; injection would put cold, unvetted percepts in every prompt. Revisit if lookup alone proves insufficient.
- **Make the model's `producer` mandatory**: rejected — still relies on the model, and a schema error costs a turn.
- **Detect user intent with the model**: rejected — a second call per turn for a rule that wording catches.

## Consequences

Facts the user asked to be kept survive the session boundary without depending on the model's labelling; earlier sessions' inferences become reachable by an explicit lookup, at the cost of reading the project's sibling session files on each `get_memory`. Known limits: the intent heuristic is wording-based and mostly English; sibling lookup does not extend to `list_memory`; a user-intent turn that also records an unrelated inference marks it user-stated. Validate with the long-session benchmark's before/after (`data/tq-cal-*` in the editorial repo).
