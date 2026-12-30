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

	tea "charm.land/bubbletea/v2"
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

// runTuitesterProgram runs the viewer's event loop — a seam so the
// command's setup (read, parse, mode resolution, view construction) is
// testable without entering a real terminal loop, the same shape as
// runProgram for runREPL.
var runTuitesterProgram = func(v tuitesterView) error {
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
	maxOff := len(v.lines) - v.visibleLines()
	if maxOff < 0 {
		maxOff = 0
	}
	if v.offset > maxOff {
		v.offset = maxOff
	}
	if v.offset < 0 {
		v.offset = 0
	}
}

func (v tuitesterView) Init() tea.Cmd { return nil }

func (v tuitesterView) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.height = msg.Height
		if v.pinnedW == 0 {
			if msg.Width != v.width {
				v.width = msg.Width
				v.render()
			}
		}
		v.clamp()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return v, tea.Quit
		case "up", "k":
			v.offset--
		case "down", "j":
			v.offset++
		case "pgup":
			v.offset -= v.visibleLines()
		case "pgdn", "pgdown": // KeyPgDown.String() is "pgdown"; accept the abbreviation too
			v.offset += v.visibleLines()
		case "home", "g":
			v.offset = 0
		case "end", "G":
			v.offset = len(v.lines)
		case "m":
			if !v.raw {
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
	return tea.NewView(v.viewString())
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
	body := strings.Join(v.lines[v.offset:end], "\n")
	for n := end - v.offset; n < vis; n++ {
		body += "\n"
	}
	src := "mode: " + string(v.mode)
	if v.raw {
		src = "raw replay"
	}
	status := fmt.Sprintf(" tuitester %s · %s · w%d · L%d/%d · %s · ↑↓/jk scroll · m mode · r raw · q quit",
		v.file, src, v.width, v.offset+1, len(v.lines), v.flash)
	return body + "\n" + colorize(status, tkMuted.sgrFg())
}

func newTuitesterCmd() *cobra.Command {
	var modeFlag string
	var widthFlag int
	var rawFlag bool
	cmd := &cobra.Command{
		Use:   "tuitester [file]",
		Short: "render a transcript dump in a test TUI",
		Long: `tuitester renders a transcript dump (written by the TUI's /dump) — or any
plain transcript file — through milk's real render pipeline in its own
scrollable TUI. Edit the file, run it again: same pipeline, your content.

Keys: ↑↓/jk scroll, pgup/pgdn page, home/end, m cycle the colorize mode,
r replay the dump's as-painted section, q quit.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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
	return cmd
}
