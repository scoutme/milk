# 117. State bundles: `milk state export|import` moves memory and sessions between machines

Date: 2026-12-31

Status: Accepted (tier 1 of issue #599; live sharing/sync is a deferred tier 2 that reuses this format as its wire shape)

## Context

milk's state — the Percept store (`~/.milk/memory/`) and the session store
(`~/.milk/sessions/`) — is trapped in one `~/.milk` on one machine. Users who
switch boxes, or who want a backup they can actually inspect, had no supported
path: copying the directory by hand risks importing a stale `index.json`,
sessions keyed to a cwd that does not exist on the target, and no integrity
story at all. Issue #599 asked for state remoting; the agreed scope for v1 is a
**bundle transport**, not live sync — one command pair, one file, no daemon.

## Decision

`milk state export <dest.tar.gz>` and `milk state import <bundle.tar.gz>`
(`cmd/milk/state.go`, core in `internal/state/`).

- **The bundle mirrors the state-root layout verbatim.** A gzip-compressed tar
  whose entries are the on-disk paths themselves (`memory/global.json`,
  `sessions/<uuid>.json`, `sessions/<uuid>.history`, workflow artefacts, and —
  only with `--include-config` — `config.json`). Mirroring means import decodes
  every member with the exact code the live store uses (`memory.StoreFile`,
  `session.Session`) — there is no parallel serialization format to drift.
  `memory.storeFile` became exported (`memory.StoreFile`, a type alias) so the
  bundle shares one definition with the store, not two.
- **`manifest.json` is the first entry and the contract.** Schema version
  (`milk_state_bundle: 1`), provenance (created-at, hostname, milk version,
  source state root), a human-readable `counts` summary, and one SHA-256 + size
  per member. Import rejects an unknown version rather than guessing, verifies
  every member against its recorded hash, and refuses members the manifest does
  not list. Members are written sorted by path, so two exports of the same state
  are byte-stable for a fixed clock — diffable and cacheable.
- **Only known state directories are read.** `memory/` (`.json`/`.jsonl` files),
  `sessions/` (session JSON, `.history` sidecars, `.workflow.*` artefacts) and
  the optional `config.json`. Everything else under the root (`otel/`, `dumps/`,
  `plugins/`, …) stays behind. Export is read-only with respect to the state
  root — it never writes, locks, or mutates.
- **Config is excluded by default, in both directions.** The config can hold API
  keys; `--include-config` (export) and `--import-config` (import) are explicit
  opt-ins, and an import that skips a bundled config says so in its warnings.
- **Import merges, never clobbers.** Sessions are copied by UUID — an existing
  session id is skipped unless `--force`. Percept stores merge by percept ID:
  new IDs are added, existing IDs keep the local copy unless `--force` **and**
  the incoming one is strictly newer (`UpdatedAt`); engrams merge the same way;
  edges dedup by (from, to, relation). `global-archive.jsonl` is appended,
  deduplicated on (archived_at, percept id). Writes go through temp-file +
  rename, the same durability path the live stores use.
- **`index.json` is regenerated, never copied.** The session index is derived
  state; the bundle does not carry it. Import rebuilds it from every session
  file on disk after the merge (existing + imported), keyed by each session's
  cwd and sorted by last-used — the same shape and ordering the live store
  writes, so the target's own sessions keep their entries.
- **`--remap-cwd old=new` fixes cross-machine paths.** A session imported from
  another machine carries that machine's checkout paths; the flag rewrites the
  `cwd` field (field-preserving — unknown keys survive via
  `map[string]json.RawMessage`) and the regenerated index keys follow.
  `--dry-run` reports the full merge plan without writing; `--json` emits the
  result machine-readably.
- **Out of scope for v1**: session-ID remapping (the UUID *is* the identity;
  collisions are skipped, not rewritten) and anything live/synchronized —
  tier 2 builds on this bundle format as its wire shape rather than inventing
  a second one.

## Consequences

- Moving machines is one command pair and one inspectable file; the manifest
  makes a bundle self-describing (version, provenance, integrity) without milk
  involved.
- Merge-never-clobber keeps a careless import from destroying local memory,
  at the cost of a `--force` escape hatch users must discover in the warnings.
- The mirrored layout ties the bundle to the on-disk formats — which
  `docs/reference/stability.md` already freezes for the session store — so
  format drift would break the frozen contract, not just the bundle.
- Config exclusion by default means the common bundle carries no secrets; the
  opt-in flags make the secret-carrying path explicit in shell history.