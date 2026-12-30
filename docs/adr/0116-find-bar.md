# 116. Find bar: ctrl+f searches the transcript, panels and attached views

Date: 2026-12-30

Status: Accepted (amends [ADR-0103](0103-keyboard-panel-focus.md)'s paging aliases)

## Context

milk had no in-TUI search. Finding earlier output meant scrolling by hand or
`/export` + grep outside the app — a real gap for a transcript that grows all
session (issue #595). The natural chord was already taken: ADR-0103 gave
panel paging the `ctrl+u`/`ctrl+f` readline-style aliases next to pgup/pgdn.

The user's call: **ctrl+f = find / next match, ctrl+shift+f = back-search**,
retiring the paging aliases — pgup/pgdn and the arrows are enough for paging.
`/` was rejected as a chord (it belongs to the slash-command idiom), and the
feature must cover all three places text lives: the transcript, the focused
side panel, and an attached view (background job / workflow / file preview).

## Decision

One find bar, three scopes, resolved once when the bar opens — focused panel
> attached view > transcript — and pinned for the search's lifetime
(`cmd/milk/find.go`; the design walkthrough is
[docs/internal/design/find-bar.md](../internal/design/find-bar.md)).

- **Keys**: `ctrl+f` opens and steps forward, `ctrl+shift+f` opens in back
  mode and steps backward (both modifier orderings bound — the kitty
  protocol can deliver either); `↑`/`↓` step too; Enter jumps and closes
  keeping the highlights (resumable), Esc closes and clears, Ctrl+C closes
  the bar **and falls through** to interrupt/quit in the same press.
- **Rendering**: the bar lives in the hint slot (it beats completion hints
  and the idle tip — the user's active task wins) as `/query 3/47`
  (`?query` in back mode). Transcript/attach matches underline in place with
  the current one reverse-video; panel scope filters the rows down to the
  matches (the title row always stays — the tab strip reads row 0).
- **Matching**: rune-wise, case-insensitive per-rune `unicode.ToLower` —
  never `strings.ToLower`, whose special casing (İ → "i̇") is not
  length-preserving and would shift offsets. Offsets come from the
  ANSI-stripped line and apply through `sgr.Highlight`, whose coordinates
  count visible runes — the styled row keeps its own styling. Highlights are
  fixed SGR pairs (4/24, 7/27): theme-independent and testable without a
  TTY.
- **Panel scope keeps a display→raw map** (`origLine`), maintained by the
  one filter pass in `sidePanelLines` and read at exactly the boundaries
  that mix coordinate spaces: `panelActivateRow` (covering every cursor and
  click caller), `panelClickAction`'s id reads, and `gridCellIDs` (the
  multi-root cursor walk). Enter-close lifts the filter and carries the
  cursor to the raw row it pointed at.
- **The embedded shell keeps ctrl+f/ctrl+u**: the directbash pane forwards
  keys to readline, where those chords are forward-char and kill-line. The
  bar stands down there (Update's interception skips the pane).

## Consequences

- The `ctrl+u`/`ctrl+f` paging aliases are gone (issue #595); pgup/pgdn
  page as before. This partially reverses ADR-0103's alias detail — the
  aliases were a convenience next to pgup/pgdn, and the find chord is worth
  more.
- ctrl+r/ctrl+s stay input-history search; the find bar is the transcript's
  search, and the two are documented side by side in the key table.
- Matches recompute on query change and when the row source changes (the
  transcript cache rebuild, the attach resync, the panel filter pass) — not
  live per keystroke over a growing buffer beyond those points, per the
  issue's "not live" scope note.
- A query spanning a wrap boundary does not match (matching runs on display
  rows) — the same limitation every line-based find has.
