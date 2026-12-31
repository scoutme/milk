# Find bar — ctrl+f search across transcript, panels and attached views

Issue #595 · ADR-0116 · status: implemented

## Need

milk had no in-TUI search. Finding earlier output meant scrolling or
`/export` + grep. The panel keys already occupied the natural search chord:
ctrl+f/ctrl+u were paging aliases next to pgup/pgdn (ADR-0103). The user's
call: **ctrl+f = find / next match, ctrl+shift+g = back-search** (the
browser find-previous chord — ctrl+shift+f is Windows Terminal's search), retiring
the ctrl+u/ctrl+f paging aliases (pgup/pgdn and the arrows stay sufficient
for paging).

## Surfaces and semantics

One find bar, three scopes — resolved once at open (focused panel >
attached view > transcript) and pinned for the search's lifetime:

| scope | rendering | stepping (ctrl+f / ctrl+shift+g; ↑ / ↓ = history) |
|---|---|---|
| transcript | every match underlined, current one reverse-video | viewport scrolls the match into view (centred) |
| focused panel | rows filtered to matches; title row (row 0) always kept — the tab strip reads it | row cursor moves to the match, panel scrolls to follow |
| attached view | like the transcript | `attached.vp` scrolls the match into view |

Keys while the bar is open (it owns every key): printable runes extend the
query (pastes are sanitised — control chars stripped), backspace deletes,
ctrl+f / ctrl+shift+g step forward/back (wrapping), ↑/↓ walk the search
history (accepted queries — Enter records them, repeats dedup, cap 50;
typing resumes the live query), Enter
jumps to the current match and closes the bar keeping the highlights (the
next open starts empty — the query lives in the history), Esc
closes and clears everything, ctrl+c closes the bar **and falls through** to
the normal interrupt/quit path in the same press. The bar renders in the
hint slot (it beats completion hints and the idle tip — same precedence
rule), as `/query 3/47` (`?query` in back mode, `no matches`, a dim
`· panel-name` / `· view` suffix when scoped).

Exceptions: the embedded PTY shell keeps ctrl+f/ctrl+u as readline keys —
the bar stands down there (Update's interception skips the pane); pending
prompts/wizards sit above the interception, so the bar opens only when no
decision is pending.

## Matching

Rune-wise, case-insensitive, per-rune `unicode.ToLower` — **not**
`strings.ToLower`, whose special casing (İ → "i̇") is not length-preserving
and would shift every offset. Matches are computed on the ANSI-stripped
line and applied via `sgr.Highlight`, which counts visible runes — so the
styled row keeps its own styling and the coordinates stay exact. Highlights
are fixed SGR pairs (4/24 underline, 7/27 reverse) — theme-independent,
testable without a TTY. Overlapping occurrences are taken
non-overlapping (left to right); the match list is capped at
`findMaxMatches`.

Matching runs on the *display* rows (the wrapped transcript cache, the
attach view's wrapped rows), so a query spanning a wrap boundary does not
match — the same limitation every line-based find has.

## Refresh

Matches recompute on query change (typing/backspace/paste) and whenever the
row source changes: the transcript cache rebuild in `setViewportContent`,
the attach resync in `syncAttachedContent`, and — panel scope — inside
`sidePanelLines`' filter pass, which also maintains the keep map
(`origLine[display] = raw`). The keep map translates display→raw at
`panelActivateRow` (one point, covering every cursor/click caller),
`panelClickAction`'s project-id reads, and `gridCellIDs` (the multi-root
cursor walk counts filtered ids). Indices are append-only-stable; `clamp`
covers shrink (e.g. `/clear`).

Enter-close on the panel scope lifts the filter; the cursor is carried over
to the raw row it pointed at so it never lands on a stranger.

## Structure

All of it lives in `cmd/milk/find.go` (`findState`, `handleFindKey`,
recompute/step/render helpers, pure `foldRunes`/`findSpans`/
`filterPanelLines`), with thin hooks in `repl.go` (Update interception,
model field, paging-alias removal), `layout.go` (hint slot, transcript
recompute+highlight), `attach.go` (alias removal, attach recompute+
highlight), `panel_common.go` (filter pass), `panel_focus.go` (keep-map
translation), `keymap.go` (bindings). Design pinned against source before
implementation; decisions taken without a further round-trip and flagged
to the user: match count lives in the bar (not the status bar), ctrl+c is
close-then-fall-through in one press, back mode's initial selection is the
last match overall.