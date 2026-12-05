# 110. Multi-root panels — one root list, two views

Date: 2026-12-05

Status: Accepted

## Context

Issue #501: the files and git panels (ADR-0066) render exactly one root — the session cwd. Real work routinely spans roots: a service plus a sibling library checkout, dotfiles next to a project, artifacts kept outside the repo. The only way to see another root was to restart milk elsewhere (losing the session) or symlink it into the tree (polluting the working index and the agent's view of it). The cwd itself could not move (`/cd` was rejected long ago): it is the session's identity — store scoping, `CWDHash` permission grants, changeset bookkeeping all hang off it.

The machinery underneath already supports multiple roots: `indexFor(cwd)` is a registry of per-directory indexes (ADR-0057, `fileIndexMaxIndexed = 4`), the preview/diff plumbing (`fileDiffBuffer`, `filePreviewBuffer`, `workingTreePreview`, `gitShow`) already takes the directory as its first argument, and the panel framework's `lines`/`ids` arrays are opaque to their consumers — nothing but the click handlers knows what an id means.

## Decision

**One shared root list, not per-panel state.** `/root` (top-level, not under `/panel`) manages the roots both panels render: the session cwd is root #0 and is never removable; up to `panelRootMax` (**2** — the review of the first cut: roots render side by side as columns, and three would need either tabs (hidden roots are invisible roots) or unreadable column widths). Roots are workspace state the user names explicitly; panels are views. `/root add <path>` (accepts `@`-paths and `~`, requires an existing directory, refuses the cwd and duplicates), `/root remove <path|#n>` (numbered as `/root list` shows them; never stats, so a vanished directory is still removable), `/root list`. A static dim hint at the bottom of the file tree (`· /root add <path> …`) is the discoverability twin while another root fits — deliberately a non-row with no id: the first cut's click-to-prefill gesture was reviewed as an awkward half-action and is gone.

**Side-by-side grid, not a vertical stack.** The review of the first cut rejected the vertical listing — a stacked second root sat below the panel's fold and read as invisible. With two roots the panels claim **double width** (`panelWidthOf` — the budget/fit machinery sees the doubled width like any other) and `gridZip` lays the two per-root columns side by side inside it (`left │ right`, shorter column padded). Row ids travel per column (`projectIDs`/`projectIDsRight`, `gitIDs`/`gitIDsRight`), a click's character column picks the cell (`panelCellCol`), and the keyboard cursor walks cells column-major with ↑↓ — Enter and the double click act on the cell the cursor/click is on. The cursor highlight tints one cell, not the whole row. The wheel scrolls the panel window *weighted*, the twin of the transcript's scroll: the tick moves a target and the shared critically damped spring glides there (`smoothPanelScroll` / `stepPanelScrolls`, `scrollWheelLines` per tick), standing down the moment something else moves the window.

**Root-qualified row ids in multi-root mode only.** Every path id and expansion key gains an `r<idx>:` prefix (`r1:src/main.go`, `r1:d:cmd/`) when more than one root is open, so two roots can hold the same path without colliding in the row ids, the expansion state, or the click handlers; `splitRootID` parses the prefix and `rootPath(idx)` resolves it back to the owning directory, against which previews, diffs, `git show` and the working-tree preview all run. Single-root mode parses nothing and qualifies nothing — its output stays byte-identical to the pre-#501 panels (bare ids, no headings), which is what keeps every existing test honest. Sentinels (the changes row `wt:`) stay unqualified and resolve to the cwd; the changes row additionally gates on `idx == 0` so a root1 file literally named `wt:` remains a file. Headings (`⌂ <label>`) are non-interactive rows; the git panel's per-root header row (`⌂ <label> ⎇ <branch> ✎N`) doubles as that root's working-tree click target (`r<idx>:worktree`). The line budget (`projectTreeMaxLines`) is per column.

**Folder-bound persistence, same feature gate.** Roots persist in the existing panel-state file (ADR-0078) as a `roots` array: entries under the session cwd are stored relative to it, others absolute, so a moved checkout degrades gracefully instead of stranding dead entries. Load resolves relative entries against the cwd, skips duplicates and never re-adds the cwd itself. Persistence rides the `remember_panel_state` gate like every other panel preference — with it off, roots are session-only.

**Refresh stays on the 3 s tick, now parallel.** The poll fetches every root off the UI goroutine in one `tea.Cmd`: the cwd's and each extra root's fileindex `get()` run concurrently (each may wait up to 2 s for a first build — serializing would stack that per root against the tick), and `gitLog` per root runs concurrently for the same reason (`gitGraphTimeout` per root). Extra roots arrive in `projectDataMsg.extra` / `gitDataMsg.extra`; a missing map entry renders `(loading…)`, a root removed mid-flight is pruned rather than resurrected. Per-root transient git failures keep that root's last good snapshot without touching the others — the cwd's message-level transient rule is unchanged. The session changeset (issue #331) stays cwd-scoped: only root #0 shows change glyphs; extra roots' previews resolve per-root but their status is not tracked.

**Recency (ADR-0089)**: `rebuildGitLines` is now the single place the git panel stamps — the poll handler and `/root` mutations share it, so a root added or removed (a real change in what the panel draws) counts as content, while a no-change refresh does not.

## Alternatives considered

- **Per-root tabs inside each panel**: rejected — hidden roots are invisible, and side-by-side visibility is the entire value of the feature; tabs also multiply the panel framework's region state for no gain.
- **Symlinking the other tree into the repo**: rejected — pollutes the working tree, confuses `git status`/the index, and the agent's view of the project becomes a lie.
- **`/cd` to move the session cwd**: rejected — cwd is the session identity (store, grants, changeset), and it still yields only one root at a time.
- **Driving the panel from the agent's `project_map`**: rejected — the panels must work with no turn in flight, and `project_map` is the escalation agent's summary, not a navigation surface.
- **Qualifying ids in single-root mode too** (one code path): rejected — byte-identical single-root output is what lets the entire existing test suite stand as the regression net for this change.

## Consequences

- `fileIndexMaxIndexed` (=4) is now a user-visible cap (`/root` enforces it before the registry would evict); raising the root cap requires raising the index cap first.
- The changeset, its auto-open edges and the git status event state remain cwd-scoped — extra roots do not drive panel auto-open, and their trees show no change glyphs. A per-root changeset is a possible follow-up.
- `@`-completion stays cwd-scoped; candidates across open roots is a possible follow-up (the mention path already emits cwd-relative/absolute paths that resolve).
- Triple-click @-mention across roots inserts a cwd-relative path when the file lives under the cwd, absolute otherwise — both resolve through the input's @-handling.
