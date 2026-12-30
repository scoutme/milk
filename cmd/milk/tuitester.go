package main

// milk tuitester — the consumer side of /dump (transcriptdump.go): a
// standalone TUI that renders a transcript dump, or any plain transcript
// file, through the REAL pipeline (transcript buffer → colorize → wrap →
// tint) so a transcript's rendering can be inspected and re-tested after
// hand-editing, outside a live session. Same program shape as milk eval's
// CLI presence: a cobra subcommand, `milk tuitester <file>`.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/scoutme/milk/internal/oversight"
)

// renderTranscriptFile runs display-form transcript input through the real
// TUI pipeline at the given mode and width — what a live session with the
// same transcript, mode and width would paint.
func renderTranscriptFile(input string, mode ColorizeMode, width int) string {
	if width < 20 {
		width = 80
	}
	st := &interactiveState{cwd: "", notifier: oversight.Noop{}}
	m := newModel(context.Background(), st, nil, dispatchAgents{}, nil)
	m.width = width
	m.colorizeMode = mode
	m.colorizeForce = true
	m.transcript.WriteString(input)
	return m.wrappedTranscript()
}

// nextColorizeMode walks off → fenced → balanced → full for the viewer's
// mode-cycling key.
func nextColorizeMode(m ColorizeMode) ColorizeMode {
	switch m {
	case ColorizeOff:
		return ColorizeFenced
	case ColorizeFenced:
		return ColorizeBalanced
	case ColorizeBalanced:
		return ColorizeFull
	default:
		return ColorizeOff
	}
}

// refreshTickMsg drives --refresh: the view stat-checks the dump file and
// re-renders when it changed (refresh=0 polls fast; refresh>0 ticks on the
// configured period), then arms the next tick.
type refreshTickMsg struct{}

// runTuitesterProgram runs the viewer's event loop — a seam so the
// command's setup (read, parse, mode resolution, view construction) is
// testable without entering a real terminal loop, the same shape as
// runProgram for runREPL. It enables xterm mouse tracking first (1000+1006
// at rest, like runREPL's prelude) so the wheel scrolls the view; tests
// swap this seam and never write the mode sequences.
var runTuitesterProgram = func(v tuitesterView) error {
	enableMouseTracking()
	_, err := tea.NewProgram(v).Run()
	return err
}

// tuitesterView is the viewer: the parsed dump plus the render state the
// keys mutate (offset, mode, raw replay). Value receiver, like the TUI's
// own key handlers — state lives in the returned model.
type tuitesterView struct {
	file     string
	meta     map[string]string
	input    string
	rendered string
	mode     ColorizeMode
	pinnedW  int // --width: terminal resizes do not re-render when pinned
	width    int
	height   int
	lines    []string
	offset   int
	raw      bool
	flash    string
	// --refresh: auto arms the watcher (flag >= 0 — the zero value stays
	// off, so a bare view never polls), refresh is0 = reload when the file
	// changes (fast stat poll), >0 = check every N seconds. Stamp of the
	// loaded file so an unchanged one never re-renders.
	auto         bool
	refresh      int
	modTime      time.Time
	size         int64
	modeOvr      bool // --mode given or the user pressed m: stop following the dump
	started      bool // the first WindowSizeMsg arrived (bottom-on-start done)
	userScrolled bool // the user scrolled: later resizes must not re-bottom
}

func newTuitesterView(file string, meta map[string]string, input, rendered string, mode ColorizeMode, width int) tuitesterView {
	v := tuitesterView{
		file: file, meta: meta, input: input, rendered: rendered,
		mode: mode, width: width, pinnedW: width,
	}
	if width == 0 {
		v.width = 80 // until the first WindowSizeMsg arrives
	}
	v.render()
	return v
}

// render fills lines from the current source: the as-painted section when
// replaying, otherwise a fresh pipeline run over the input.
func (v *tuitesterView) render() {
	if v.input == "" && !v.raw {
		v.lines = []string{"(empty transcript)"}
		return
	}
	src := v.input
	if v.raw {
		src = v.rendered
	}
	out := renderTranscriptFile(src, v.mode, v.width)
	v.lines = strings.Split(strings.TrimRight(out, "\n"), "\n")
}

// visibleLines is the body height: the last row is the status bar.
func (v tuitesterView) visibleLines() int {
	h := v.height - 1
	if h < 1 {
		return 1
	}
	return h
}

func (v *tuitesterView) clamp() {
	if v.offset > v.maxOffset() {
		v.offset = v.maxOffset()
	}
	if v.offset < 0 {
		v.offset = 0
	}
}

// maxOffset is the last scroll position: content minus the visible window.
func (v tuitesterView) maxOffset() int {
	m := len(v.lines) - v.visibleLines()
	if m < 0 {
		m = 0
	}
	return m
}

// stamp records the file's mtime/size as the loaded state, so the first
// refresh tick does not re-render an unchanged file.
func (v *tuitesterView) stamp(fi os.FileInfo) {
	v.modTime, v.size = fi.ModTime(), fi.Size()
}

// reloadIfChanged stat-checks the dump and re-reads it when it moved. A
// vanished path is skipped silently (atomic saves and deletes keep the last
// render; the next tick catches the replacement), a read or parse failure
// flashes and retries — a half-written file never blanks the view.
func (v *tuitesterView) reloadIfChanged() bool {
	fi, err := os.Stat(v.file)
	if err != nil {
		return false
	}
	if fi.ModTime().Equal(v.modTime) && fi.Size() == v.size {
		return false
	}
	data, err := os.ReadFile(v.file)
	if err != nil {
		v.flashNote("refresh: " + err.Error())
		return false
	}
	meta, input, rendered, err := parseTranscriptDump(data)
	if err != nil {
		v.flashNote("refresh: " + err.Error())
		return false
	}
	v.meta, v.input, v.rendered = meta, input, rendered
	if !v.modeOvr {
		v.mode = ParseColorizeMode(meta["colorize"]) // follow the dump's own mode
	}
	v.stamp(fi)
	return true
}

// flashNote shows a refresh diagnostic in the status bar, length-capped so
// a long error cannot shove the bar around.
func (v *tuitesterView) flashNote(s string) {
	if len(s) > 72 {
		s = s[:69] + "..."
	}
	v.flash = s
}

// refreshCmd schedules the next --refresh check: a fast poll when watching
// for file changes (refresh=0), the configured period otherwise; unarmed =
// nil.
func (v tuitesterView) refreshCmd() tea.Cmd {
	if !v.auto {
		return nil
	}
	d := 400 * time.Millisecond
	if v.refresh > 0 {
		d = time.Duration(v.refresh) * time.Second
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return refreshTickMsg{} })
}

func (v tuitesterView) Init() tea.Cmd { return v.refreshCmd() }

func (v tuitesterView) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.height = msg.Height
		first := !v.started
		v.started = true
		if v.pinnedW == 0 {
			if msg.Width != v.width {
				v.width = msg.Width
				v.render()
			}
		}
		if first && !v.userScrolled {
			v.offset = v.maxOffset() // start bottomed on the end of the transcript
		}
		v.clamp()
	case tea.MouseMsg:
		// The wheel scrolls like the main TUI's transcript (scrollWheelLines
		// per tick, direction matching up/down): wheel-up shows earlier lines.
		// Clicks and motion are ignored — selection stays the terminal's own
		// (shift+drag bypasses the1000 reporting).
		ev := newMouseEvent(msg)
		switch {
		case ev.Button == tea.MouseWheelUp:
			v.userScrolled = true
			v.offset -= scrollWheelLines
		case ev.Button == tea.MouseWheelDown:
			v.userScrolled = true
			v.offset += scrollWheelLines
		}
		v.clamp()
	case refreshTickMsg:
		if !v.auto {
			return v, nil // defensive: armed only by refreshCmd
		}
		if v.reloadIfChanged() {
			atBottom := v.offset >= v.maxOffset() // with the OLD line count
			v.render()
			if atBottom {
				v.offset = v.maxOffset() // was watching the end: follow it
			}
			v.clamp() // keeps the exact offset otherwise — refresh never yanks
			v.flash = "refreshed"
		}
		return v, v.refreshCmd()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return v, tea.Quit
		case "up", "k":
			v.userScrolled = true
			v.offset--
		case "down", "j":
			v.userScrolled = true
			v.offset++
		case "pgup":
			v.userScrolled = true
			v.offset -= v.visibleLines()
		case "pgdn", "pgdown": // KeyPgDown.String() is "pgdown"; accept the abbreviation too
			v.userScrolled = true
			v.offset += v.visibleLines()
		case "home", "g":
			v.userScrolled = true
			v.offset = 0
		case "end", "G":
			v.userScrolled = true
			v.offset = len(v.lines)
		case "m":
			if !v.raw {
				v.modeOvr = true // a chosen mode stops following the dump's
				v.mode = nextColorizeMode(v.mode)
				v.render()
				v.clamp()
				v.flash = "mode: " + string(v.mode)
			}
		case "r":
			if v.rendered != "" {
				v.raw = !v.raw
				v.render()
				v.clamp()
				if v.raw {
					v.flash = "replaying as-painted section"
				} else {
					v.flash = "re-rendering input"
				}
			}
		}
		v.clamp()
	}
	return v, nil
}

func (v tuitesterView) View() tea.View {
	view := tea.NewView(v.viewString())
	// Alt screen, declared on the view like the main TUI does: the tester
	// owns the whole terminal, so the real scrollback never moves and
	// scrolling is unambiguously the tool's own.
	view.AltScreen = true
	return view
}

func (v tuitesterView) viewString() string {
	if v.height <= 0 {
		return ""
	}
	vis := v.visibleLines()
	end := v.offset + vis
	if end > len(v.lines) {
		end = len(v.lines)
	}
	rows := v.lines[v.offset:end]
	// The scrollbar column — milk's own idiom and rules (layout.go's
	// renderSeparator): a dim │ track with a ▌ thumb while the content
	// overflows the view, a blank column when it fits. It marks the tool's
	// scrolling so it can never be confused with the terminal's scrollback.
	thumbTop, thumbBot := -1, -1
	if len(v.lines) > vis {
		thumbTop, thumbBot = scrollThumb(vis, len(v.lines), v.offset)
	}
	var b strings.Builder
	for i := range vis {
		glyph := " "
		if thumbTop >= 0 {
			if i >= thumbTop && i <= thumbBot {
				glyph = scrollThumbGlyph()
			} else {
				glyph = scrollTrackGlyph()
			}
		}
		var row string
		if i < len(rows) {
			row = rows[i]
		}
		pad := v.width - ansi.StringWidth(row) - 1 // -1: the scrollbar column
		if pad < 0 {
			pad = 0
		}
		b.WriteString(row)
		b.WriteString(strings.Repeat(" ", pad))
		b.WriteString(glyph)
		b.WriteByte('\n')
	}
	src := "mode: " + string(v.mode)
	if v.raw {
		src = "raw replay"
	}
	auto := ""
	if v.refresh == 0 {
		auto = " · auto:file"
	} else if v.refresh > 0 {
		auto = fmt.Sprintf(" · auto:%ds", v.refresh)
	}
	status := fmt.Sprintf(" tuitester %s · %s · w%d · L%d/%d · %s%s · ↑↓/jk scroll · m mode · r raw · q quit",
		v.file, src, v.width, v.offset+1, len(v.lines), auto, v.flash)
	return b.String() + colorize(status, tkMuted.sgrFg())
}

func newTuitesterCmd() *cobra.Command {
	var modeFlag string
	var widthFlag int
	var rawFlag bool
	var refreshFlag int
	cmd := &cobra.Command{
		Use:   "tuitester [file]",
		Short: "render a transcript dump in a test TUI",
		Long: `tuitester renders a transcript dump (written by the TUI's /dump) — or any
plain transcript file — through milk's real render pipeline in its own
scrollable TUI. Edit the file, run it again: same pipeline, your content.

Keys: ↑↓/jk scroll, pgup/pgdn page, home/end, m cycle the colorize mode,
r replay the dump's as-painted section, q quit.

Auto-refresh: --refresh 0 watches the file (reload on change), --refresh N
checks every N seconds. The view starts at the bottom; a refresh keeps your
scroll position (a bottomed view follows the end). The tester runs on the
alt screen with its own scrollbar, so the terminal's scrollback never moves.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fi, err := os.Stat(args[0])
			if err != nil {
				return err
			}
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			meta, input, rendered, err := parseTranscriptDump(data)
			if err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			mode := ParseColorizeMode(meta["colorize"])
			if modeFlag != "" {
				switch strings.ToLower(modeFlag) {
				case "off", "fenced", "balanced", "full":
					mode = ParseColorizeMode(modeFlag)
				default:
					return fmt.Errorf("unknown --mode %q — valid: off, fenced, balanced, full", modeFlag)
				}
			}
			v := newTuitesterView(args[0], meta, input, rendered, mode, widthFlag)
			v.stamp(fi) // loaded state; a change from here on trips the next tick
			v.auto = refreshFlag >= 0
			v.refresh = refreshFlag
			v.modeOvr = modeFlag != "" // a pinned mode stops following the dump
			v.raw = rawFlag && rendered != ""
			if v.raw {
				v.render()
			}
			return runTuitesterProgram(v)
		},
	}
	cmd.Flags().StringVar(&modeFlag, "mode", "", "colorize mode: off|fenced|balanced|full (default: the dump's own mode)")
	cmd.Flags().IntVar(&widthFlag, "width", 0, "render width in columns (default: the terminal's, re-rendered on resize)")
	cmd.Flags().BoolVar(&rawFlag, "raw", false, "replay the dump's as-painted section instead of re-rendering the input")
	cmd.Flags().IntVar(&refreshFlag, "refresh", -1, "auto-refresh: 0 = reload when the file changes, N > 0 = check every N seconds (default: off)")
	return cmd
}
