# Tool search for endpoints that don't have it: a client-side design

Anthropic's API and OpenAI's Responses API can keep tool definitions out of
the model's context until the model asks for them. Chat-completions-style
endpoints, including the local servers and open-model hosts a lot of harnesses
run on, have no equivalent that we know of, so every tool you register rides
along in full on every request. This note describes how milk emulates deferred tool loading on
such endpoints. Three decisions carry the design:
- the tools array stays constant for the whole session, so deferral never
  breaks the provider's prompt cache;
- a deferred tool that changes anything refuses to run until its schema has
  been loaded, so a guessed call cannot do damage;
- deferral switches itself on only when it is estimated to save more than it
  costs, so with built-in tools alone it stays off.

## Why bother

Anthropic's [tool search documentation](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool)
puts a typical five-server MCP setup (GitHub, Slack, Sentry, Grafana, Splunk)
at about 55K tokens of definitions before any work, and says tool-selection
accuracy degrades beyond roughly 30–50 available tools. OpenAI's
[tool search guide](https://developers.openai.com/api/docs/guides/tools-tool-search)
offers the same in its Responses API for `gpt-5.4` and later (tools marked
`defer_loading`). If your provider has the native feature, use it. This design
is for endpoints where it doesn't exist.

## Three layers, one constant tools array

Every request carries the same tool array for the whole session:

1. **Pinned full schemas.** The ten core coding tools (`bash`, `grep`,
   `read_file`, `edit_file` and a few more), plus every tool a prompt rule
   tells the model to use (memory, tasks, background agents). A rule that says
   "use `get_memory`" can't point at an invisible tool. Everything else is
   deferred: MCP tools, `agent_*` tools and milk's rarely used built-ins.
2. **`tool_search`.** One small tool: query in, matching tool schemas out,
   delivered as *tool-result text*.
3. **Stubs.** One line per deferred tool (about 270 bytes, capped at 320):
   name, one-line description, and "run `tool_search('<name>')` to load." Past
   a configurable cap (60 by default) tools get no stub and are found by search
   only.

Discovery is BM25, ported to Go from pi's `tool-search` extension. We diverge
on one point. pi's extension grows the tools array as tools are discovered. We
keep the array constant and deliver loaded schemas through message history,
because **growing the array rewrites the prefix and breaks the provider's
prompt cache on every discovery**. The native features protect the cache
too: Anthropic's sends the full list every request and defers server-side,
and OpenAI's injects discovered tools at the end of the context.

## Guessing must not work

A model can call `delete_file{"path":"x"}` without ever reading its schema.
Deferred tools are therefore classified. Read-only tools execute on valid
guessed arguments. **Mutating tools refuse until loaded.** The refusal echoes
the schema inline and marks the tool loaded, so the next call succeeds without
a search round trip and without a guessed destructive call. The loaded set is
kept in session history, so it survives a restart.

## When it engages

`tool_search: auto` is the default. On a session's first request it estimates
the net saving: the deferred tools' schema bytes, minus the stubs that replace
them, minus `tool_search`'s own schema. It engages only above a threshold:

- **Large windows** (128K tokens and up): 8,192 bytes. milk's built-in tools
  alone save about 3 KB at the `full` description tier and nothing at the
  default `lean` tier, so a session without MCP servers keeps the plain wire,
  and a large MCP set engages.
- **Smaller windows:** `min(8192, window × 4 / 64)` bytes, so the bar shrinks
  with the window the tools compete for. At 64K tokens or less it always
  engages, with no stubs, and keeps up front only the core and memory tools
  and the tools the prompt's rules name.

The estimate is stable while the deferred tool set is unchanged, so the wire
is byte-constant between turns. If an MCP server connects mid-session, the
estimate is redone. Engagement is one-way: an engaged session stays engaged,
because its history carries `tool_search` results.

When engaged, milk tells the model in one line that N tools are deferred. On
large windows the line rides in the per-turn context at the top of the user
message, which keeps the system prompt byte-constant. On small windows it goes
in the system prompt: on a 4B local model the line at the top of the message
displaced the turn's own work (a memory call in 3 of 10 sampled replies, 10 of
10 with the line in the system prompt).

```
tool_search: auto              # per-agent; the default
tool_search_pin: [...]         # always fully loaded
tool_search_stub_cap: 60       # stubs before "discoverable only"
tool_search_min_savings: 8192  # bytes of estimated saving to engage; <0 = always
```

## What we checked

These checks tested whether the design does harm. They do not show a benefit.

- **Quality.** Deferral off against on, on a hosted model and two small local
  ones, three runs per arm: no difference larger than the run-to-run noise
  (about ±0.6 on a 1–5 scenario score). That is "no harm detected", which is
  weaker than "no harm".
- **Cost without MCP servers.** Forced on with built-in tools only, deferral
  cost +10% across an A/B suite and +39% in a discovery scenario. Over an
  eight-turn session where three turns needed deferred tools, it cost +9.6%
  and +5.5% at the `lean` tier and +0.7% at `full`, with all hidden checks
  passing. The extra cost sits in the turns that discover a tool, once per
  tool. This is why `auto` stays off in that setup.
- **Function.** With the memory tools deferred too, the model found and used
  them through `tool_search`, and all checks passed.
- **Size.** On a synthetic MCP server built for the test, with 150 tools, the
  tools array went from 73 KB to 33 KB. A real server's schemas will differ.

## What we have not measured

- **Tool-selection accuracy** with many tools, which is half the reason to
  defer them.
- **A real MCP server at scale,** in cost or in quality.
- **Long sessions with MCP servers connected.** Our long sessions used
  built-in tools only.

## A closing note: guidance results touch the whole loop

A refusal that says "load the schema, then retry" is neither a success nor a
failure, and every component that assumes one or the other has to learn about
it. Testing deferral against itself found three such interactions, none
caught by unit tests:
- **The batch dispatcher** treated the corrective result as a failure and
  cancelled the sibling `tool_search` call that would have fixed it.
- **Process-local state** meant "it is now loaded" did not survive to the next
  turn.
- **The duplicate-call and runaway detectors** punished the obedient retry.

If you add a tool that returns guidance instead of a result, check batching,
persistence and loop detection first. The implementation is
`internal/agent/local/toolsearch.go`.

## Data

Per-run results, experiment files and scripts are listed file by file at
[https://milkai.dev/eval-data/](https://milkai.dev/eval-data/). Deferral A/Bs:
[`toolsearch-ab-r1`](https://milkai.dev/eval-data/#toolsearch-ab-r1),
[`toolsearch-ab-r2`](https://milkai.dev/eval-data/#toolsearch-ab-r2),
[`toolsearch-ab-r3`](https://milkai.dev/eval-data/#toolsearch-ab-r3),
[`toolsearch-reverify`](https://milkai.dev/eval-data/#toolsearch-reverify),
[`toolsearch-default-gemma`](https://milkai.dev/eval-data/#toolsearch-default-gemma),
[`toolsearch-default-qwen`](https://milkai.dev/eval-data/#toolsearch-default-qwen).
Eight-turn and memory sessions:
[`longsession-ts-r1`](https://milkai.dev/eval-data/#longsession-ts-r1),
[`longsession-ts-r2`](https://milkai.dev/eval-data/#longsession-ts-r2),
[`longsession-full-r1`](https://milkai.dev/eval-data/#longsession-full-r1),
[`longsession-full-r2`](https://milkai.dev/eval-data/#longsession-full-r2),
[`longsession-mem-r1`](https://milkai.dev/eval-data/#longsession-mem-r1),
[`longsession-mem-r2`](https://milkai.dev/eval-data/#longsession-mem-r2),
[`longsession-mem-r3`](https://milkai.dev/eval-data/#longsession-mem-r3).

---

**milk** is a coding harness where the session never ends: memory across
sessions, multi-model agents, orchestration on demand. Get it from
[milkai.dev](https://milkai.dev/) - `curl | sh`, `pip install milkai`, or
`npm install -g milkai`. Source and issues:
[github.com/scoutme/milk](https://github.com/scoutme/milk).
