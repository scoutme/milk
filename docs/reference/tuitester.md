# Transcript tester (`milk tuitester`)

`milk tuitester <file>` renders a transcript — written by the TUI's `/dump`,
or any plain transcript file — through **milk's real render pipeline** in its
own scrollable TUI. It exists because transcript-rendering bugs (literal
`**` markers, dead fold clicks, missing terminations) are only visible while
they happen: with `/dump` + `tuitester` the exact bytes that were painted
are saved to a file, can be hand-edited, and can be re-rendered on demand —
same pipeline, your content.

## The loop

1. In the TUI, when something looks wrong (or before suspecting it):
   `/dump` — writes `<state-root>/dumps/transcript-<timestamp>.txt`, or
   `/dump <path>` for an explicit destination. The transcript line prints
   the path and the exact command to re-render it.
2. Inspect the file (it is plain text with ANSI), fix or trim the content.
3. `milk tuitester <path>` — the file renders immediately; cycle modes with
   `m`, scroll, quit. Edit the file, run it again.

`milk tuitester plain.txt` also works on a file that was never a dump: a
file without the dump header is taken verbatim as the transcript input.

## The screen

The tester runs on the **alt screen** with its own **scrollbar** (milk's
usual dim `│` track with a `▌` thumb, drawn only while the content
overflows): it owns the whole terminal, so the real scrollback never moves
and scrolling can never be confused with the terminal's own — every scroll
you see is the tool's.

The view starts **bottomed** on the end of the transcript, where rendering
problems usually show.

Selection stays the terminal's own — **shift+drag** bypasses the mouse
reporting the tester enables for the wheel — and a refresh repaints the
rows under a standing highlight.

## The dump file

```
# milk-transcript-dump v1
# version: v1.1.5-90-g681f0ca
# time: 2026-12-30T10:15:04+01:00
# session: 7d99deaa-d70f-43dc-8b32-c24fab620413
# colorize: balanced
# theme: off
# width: 119
# tool_blocks: 4
# think_blocks: 2
<<<milk-input>>>
…display-form transcript (what the colorizer consumes)…
<<<milk-rendered>>>
…the bytes the TUI actually painted, ANSI included…
```

- **Metadata** lines record the environment the render happened in — the
  colorize mode and width are what a re-render should reproduce.
- **`<<<milk-input>>>`** is the replayable input: the display-form
  transcript (fold headers and container bodies materialized), exactly what
  `wrappedTranscript` colorizes. This is the section to edit.
- **`<<<milk-rendered>>>`** is the as-painted reference — useful for byte
  comparison, and replayed verbatim by `--raw`.

Markers only count on lines of their own, so transcript content can contain
marker-like text without splitting the sections.

## Keys

| Key | Action |
|---|---|
| `↑`/`k`, `↓`/`j` | scroll by line |
| `PgUp`/`PgDn` | scroll by page |
| `Home`/`g`, `End`/`G` | top / bottom |
| wheel up/down | scroll by 3 lines (same step and direction as the TUI transcript) |
| `m` | cycle the colorize mode: off → fenced → balanced → full |
| `r` | toggle replay of the dump's as-painted section |
| `q`, `Esc` | quit |

## Flags

| Flag | Action |
|---|---|
| `--mode off\|fenced\|balanced\|full` | pin the colorize mode (default: the dump's own) |
| `--width N` | pin the render width (default: the terminal's, re-rendered on resize) |
| `--raw` | start in replay of the dump's as-painted section |
| `--refresh N` | auto-refresh: `0` reloads when the file changes (fast stat poll), `N > 0` checks every `N` seconds; negative/unset = off |

## Watching a file (`--refresh`)

With `--refresh` the tester follows the file while you edit it in another
window — no re-running the command:

- `milk tuitester dump.txt --refresh 0` — reload whenever the file changes
  (polled several times a second; mtime + size gate, so an untouched file
  never re-renders).
- `milk tuitester dump.txt --refresh 5` — check every 5 seconds.

Scroll behaviour across a refresh: the view **keeps your scroll position**
— a scrolled-up view never moves — while a view sitting **at the bottom
follows the end**, so new content stays visible. Resizes behave the same
way (they never re-bottom a view you have scrolled). The colorize mode
follows the dump's own metadata on reload until you pin it (`--mode` or
the `m` key), and the status bar shows the active mode as `auto:file` or
`auto:5s`.

A half-written or broken file never blanks the view: the last good render
stays on screen with a `refresh: …` note in the status bar, and the next
tick retries once the file parses again. A deleted file keeps the last
render silently; its replacement is picked up when it appears.

## What it runs

`renderTranscriptFile` builds the same model path a live session uses —
transcript buffer → `colorizeTranscriptWrapped` → wrap → `tintFullRows` — so
what the tester shows is byte-for-byte what the TUI would paint for that
input, mode and width. The colorize modes behave exactly as `/colorize`
sets them (`off` leaves markdown markers literal; `full` is the experimental
glamour render).

The dump itself is TUI-only (it reads the live model's buffer); the tester
is a plain CLI and works on any file, on any host, without a session.
