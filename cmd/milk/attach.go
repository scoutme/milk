package main

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	viewport "github.com/scoutme/milk/internal/vp"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/livebuf"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/sgr"
)

// attachKind identifies what an attachState is showing.
type attachKind int

const (
	attachBackground attachKind = iota
	attachWorkflow
	attachShell
	attachPreview
)

func (k attachKind) String() string {
	switch k {
	case attachWorkflow:
		return "workflow"
	case attachShell:
		return "shell"
	case attachPreview:
		return "preview"
	}
	return "background"
}

// attachState is non-nil while the TUI is showing a live-attach view over a
// background job's or workflow's live buffer instead of the main transcript
// viewport (ADR-0047; issue #154) — the same View()/handleResize()
// substitution shape as ptyPane, generalized to a plain streamed-text buffer
// rather than a full VT100 emulation, since this is a read-only view, not an
// interactive terminal.
type attachState struct {
	kind attachKind
	// jobID identifies which Job this is (kind == attachBackground); empty
	// for a workflow, since the TUI shows at most one active workflow at a
	// time (m.workflowState) and so needs no per-instance ID to disambiguate.
	jobID string
	label string
	buf   *livebuf.Buffer
	vp    viewport.Model
}

// attachPollInterval is how often the attach view's content is refreshed
// while attached. A background job's Live buffer is written to directly by
// its own goroutine with no accompanying tea.Msg (see internal/agent/local's
// Job.Live) — so, like the memory panel's periodic poll, the attach view
// needs its own tick to notice new content rather than waiting for some
// other message to trigger a redraw. Workflow chunks additionally get an
// immediate resync from their own WorkflowChunkMsg handler, so this tick is
// belt-and-suspenders for the workflow case but load-bearing for background
// jobs.
const attachPollInterval = 500 * time.Millisecond

type attachRefreshMsg struct{}

func attachRefreshTick() tea.Cmd {
	return tea.Tick(attachPollInterval, func(time.Time) tea.Msg {
		return attachRefreshMsg{}
	})
}

// startAttach begins showing buf in place of the main transcript. A second
// call while already attached (e.g. double-clicking a different background
// job row) simply re-targets the existing attach view at the new buffer,
// rather than requiring a detach first.
func (m *model) startAttach(kind attachKind, jobID, label string, buf *livebuf.Buffer) tea.Cmd {
	if buf == nil {
		return nil
	}
	m.clearAttachSelection() // a new target is a fresh view — no stale highlight
	m.attached = &attachState{
		kind:  kind,
		jobID: jobID,
		label: label,
		buf:   buf,
		vp:    viewport.New(viewport.WithWidth(m.vpWidth()), viewport.WithHeight(m.viewportHeight())),
	}
	m.syncAttachedContent()
	// Static previews open at the TOP: syncAttachedContent's sticky-bottom
	// rule exists for LIVE buffers (job output follows the newest line), but
	// its atBottom capture reads true on a brand-new empty viewport — so a
	// fresh preview would otherwise open already scrolled to its END (the
	// tail of a diff, not its start). Live kinds keep the sticky rule.
	if kind == attachPreview {
		m.attached.vp.GotoTop()
	}
	obs.Debug("attach.start", "kind", kind.String(), "job", jobID, "label", label)
	return attachRefreshTick()
}

// detachAttach stops showing the attach view and returns to the normal
// transcript. The underlying buffer is untouched and keeps accumulating
// (for a still-running job/workflow) even while nothing is attached to it.
func (m *model) detachAttach() {
	if m.attached == nil {
		return
	}
	obs.Debug("attach.stop", "kind", m.attached.kind.String(), "job", m.attached.jobID, "label", m.attached.label)
	m.clearAttachSelection()
	m.attached = nil
}

// clearAttachSelection resets the attach view's selection state (issue #207).
func (m *model) clearAttachSelection() {
	m.attachSelAnchorLine = -1
	m.attachSelAnchorCol = 0
	m.attachSelEndLine = -1
	m.attachSelEndCol = 0
	m.attachSelDragging = false
	m.attachSelText = ""
}

// attachContentLines builds the attach view's content lines from the live
// buffer's current snapshot: the header line (plus the parallel-workflow
// note when applicable), a blank separator, then the wrapped body. This is
// the single coordinate space shared by rendering (syncAttachedContent) and
// selection (attachSelectionText / handleAttachMouse) so line indices can't
// drift between what's shown and what a click maps to: line 0 is the first
// row of the "── attached: … ──" header (which wraps to the viewport when
// the label is long — a job label is its full task text, issue #568), the
// body starts after the blank line.
func (m *model) attachContentRowsJ() ([]string, []string) {
	vw := m.vpWidth()
	header := dim(fmt.Sprintf("── attached: %s — Esc to detach ──", m.attached.label))
	if m.attached.kind == attachWorkflow && m.workflowState != nil && m.workflowState.ParallelExec {
		header += "\n" + dim("parallel workflow — worker output is not streamed live; per-item start/finish lines appear instead")
	}
	// The label is the job's full task text (local.Job.Label) and can be far
	// wider than the terminal: wrap the header to the viewport exactly like
	// the body (issue #568), so a long label can't push the task body below
	// the fold. Keep the unwrapped plain for the joints walk — wrapped
	// header rows then join as soft wraps, the body's own pattern — while
	// the parallel-note break stays hard in both.
	headerPlain := ansi.Strip(expandTabsForWrap(header))
	if vw > 0 {
		header = wrapRows(header, vw)
	}
	body := m.attached.buf.Snapshot()
	bodyPlain := ansi.Strip(expandTabsForWrap(body))
	if vw > 0 {
		body = wrapRows(body, vw)
	}
	full := header + "\n\n" + body
	// One gap walk over the combined rows+plain: the header's soft wraps and
	// hard breaks, the blank-line seam and the body's soft wraps all come
	// out of the same derivation (same rule as the transcript's copy joints).
	joints := rowsJoints(full, headerPlain+"\n\n"+bodyPlain)
	return strings.Split(full, "\n"), joints
}

func (m *model) attachContentLines() []string {
	lines, _ := m.attachContentRowsJ()
	return lines
}

// attachSelectionText extracts the selected text from the attach view's
// content lines (panelSelectionText strips the ANSI per line), mirroring
// selectionText() for the transcript — including its wrap joints, so
// soft-wrapped body rows copy without spurious newlines.
func (m *model) attachSelectionText() string {
	if m.attached == nil || m.attachSelAnchorLine < 0 {
		return ""
	}
	lines, joints := m.attachContentRowsJ()
	return selectedTextJ(lines, joints, m.attachSelAnchorLine, m.attachSelAnchorCol, m.attachSelEndLine, m.attachSelEndCol)
}

// syncAttachedContent rebuilds the attach viewport's content from the live
// buffer's current snapshot, applying the attach selection highlight (issue
// #207) before the background tint — tintBlock re-applies the row background
// after every SGR reset, so the reverse-video spans keep their tint, and its
// padding measures the stripped line either way. Sticky-bottom, matching the
// main transcript's own convention: only auto-scrolls when already at the
// bottom, so a user who has scrolled up to read earlier output isn't yanked
// back down by new content arriving.
func (m *model) syncAttachedContent() {
	if m.attached == nil {
		return
	}
	vw := m.vpWidth()
	vpH := m.viewportHeight()
	if m.attached.vp.Width() != vw {
		m.attached.vp.SetWidth(vw)
	}
	if m.attached.vp.Height() != vpH {
		m.attached.vp.SetHeight(vpH)
	}
	atBottom := m.attached.vp.AtBottom()
	lines := m.attachContentLines()
	// Find bar (issue #595), attach scope: the live buffer is the row
	// source — recompute on every resync so a growing job output keeps
	// its matches fresh, then paint them before the selection highlight
	// and the tints (both of which only add escapes around what is
	// already there, so the order cannot shift match coordinates).
	if m.find.scope == findScopeAttach && m.find.query != "" && (m.find.active || m.find.kept) {
		m.findRecomputeAttach(lines)
		m.clampFindIdx()
	}
	if m.findHighlightOn(findScopeAttach) {
		m.applyFindHighlights(lines)
	}
	if m.attachSelAnchorLine >= 0 && m.attachSelEndLine >= 0 {
		lines = highlightSelection(lines, m.attachSelAnchorLine, m.attachSelAnchorCol, m.attachSelEndLine, m.attachSelEndCol)
	}
	content := strings.Join(lines, "\n")
	// Full-row surfaces (the /think view's thinking rows, and any diff rows
	// in the content — issue #273) get their pad here — after the selection
	// step, so the shared click/copy coordinate space (attachContentLines)
	// stays free of the render-time pad — and before the panel tint below,
	// whose wrap leaves the row's own background in charge of the pad cells.
	content = tintFullRows(content, vw)
	// Tint every row of the attach view with the same subtle background used
	// to set an alternating side panel apart from the main transcript —
	// applied unconditionally here (not alternating with anything) so the
	// whole area reads as visually distinct from the live conversation
	// underneath it while attached.
	if bg := panelAltBackgroundCode(); bg != "" {
		content = tintBlock(content, vw, bg)
	}
	m.attached.vp.SetContent(content)
	if atBottom {
		m.attached.vp.GotoBottom()
	}
}

// tintBlock pads every line of content to width (so the background tint
// spans the full row, not just the underlying text) and applies bg via
// withPanelBackground, mirroring renderSidePanel's per-line treatment.
// Width is measured in terminal cells (ansi.StringWidth), so rows carrying
// wide glyphs — or an already-applied full-row pad like the thinking surface
// — are padded to exactly width and never past it.
func tintBlock(content string, width int, bg string) string {
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if lineW := ansi.StringWidth(line); width > 0 && lineW < width {
			line += strings.Repeat(" ", width-lineW)
		}
		lines[i] = sgr.WithBackground(line, bg)
	}
	return strings.Join(lines, "\n")
}

// handleAttachKey handles every key while attached: Esc clears an active
// selection first (mirroring the transcript's esc-clears-selection
// convention), then detaches; ctrl+c copies the attach selection; everything
// else is swallowed — this is a read-only view, not an input surface, and
// arrow keys in particular stay reserved for input-history navigation
// elsewhere in the TUI, never repurposed here for scrolling. One deliberate
// exception, matching the focused panels' type-to-focus rule (ADR-0103): the
// text-editing keys (backspace, delete, ctrl+h) are *input* intent, never
// view navigation — they hand focus to the input and apply there.
func (m model) handleAttachKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.attachSelAnchorLine >= 0 {
			m.clearAttachSelection()
			m.syncAttachedContent()
			return m, nil
		}
		// Layered peel mirrors the main path: a focused panel returns its
		// focus first (the preview stays attached), and only a main-focused
		// esc detaches the view.
		if m.focusedPanel() != regionNone {
			m.panelFocus = regionNone
			m.syncLayout()
			return m, nil
		}
		m.detachAttach()
		m.syncLayout()
	case "ctrl+c":
		// handleCtrlC is unreachable while attached (keys route here first),
		// so copy needs its own branch — only when a selection exists;
		// otherwise ctrl+c stays swallowed exactly as before (issue #207).
		if m.attachSelText == "" && m.attachSelAnchorLine >= 0 && m.attachSelDragging {
			m.attachSelText = m.attachSelectionText()
		}
		if m.attachSelText != "" {
			copyToClipboard(m.attachSelText)
			m.copyFeedback = fmt.Sprintf("copied %d chars", len([]rune(m.attachSelText)))
			m.clearAttachSelection()
			m.syncAttachedContent()
			return m, copyFeedbackClearCmd()
		}
	// Panel navigation stays available while a preview owns the main area
	// (the panels stay visible — keyboard parity with the mouse, which
	// dispatches panel clicks ahead of the attach view). Mirrors handleKey
	// exactly so the two paths can't drift: rotation, the row cursor, the
	// row's action (a new preview simply replaces this one), and paging of
	// the focused panel.
	case "shift+pgup":
		m.rotatePanelFocus(-1)
		return m, nil
	case "shift+pgdown", "shift+pgdn":
		m.rotatePanelFocus(1)
		return m, nil
	case "tab", "shift+tab":
		// Same rule as everywhere (handleTabKey owns it): completion first,
		// rotation only outside any completion context — the guard lives in
		// one place so idle, busy and attached can't drift.
		dir := 1
		if msg.String() == "shift+tab" {
			dir = -1
		}
		return m.handleTabKey(dir), nil
	case "up", "down":
		if region := m.focusedPanel(); region != regionNone {
			delta := 1
			if msg.String() == "up" {
				delta = -1
			}
			m.movePanelCursor(region, delta)
			m.syncLayout()
			return m, nil
		}
		// Main focus: the attached content IS the visible main viewport —
		// line-scroll it the way the transcript would.
		if msg.String() == "up" {
			m.attached.vp.ScrollUp(1)
		} else {
			m.attached.vp.ScrollDown(1)
		}
		return m, nil
	case "pgup":
		// Issue #595 retired the ctrl+u/ctrl+f paging aliases here too:
		// ctrl+f is the find bar's key (the bar sits above this handler
		// in Update), pgup/pgdn page.
		if m.focusedPanel() != regionNone {
			m.scrollFocusedPanel(-1)
			return m, nil
		}
		m.attached.vp.HalfPageUp()
		return m, nil
	case "pgdown":
		if m.focusedPanel() != regionNone {
			m.scrollFocusedPanel(1)
			return m, nil
		}
		m.attached.vp.HalfPageDown()
		return m, nil
	case "enter":
		// The focused panel's Enter is its row's action (the double-click
		// twin) — with a preview open it opens the next one. Main focus
		// stays a no-op: there is no submittable input in this view.
		if region := m.focusedPanel(); region != regionNone {
			cmd, _ := m.panelActivateRow(region, m.panelCursorLine, m.panelCursorCell)
			m.syncLayout()
			return m, cmd
		}
		return m, nil
	case "backspace", "delete", "ctrl+h":
		// Same handoff rule as the focused panels (type-to-focus): these
		// keys only mean text editing, never view navigation — forward to
		// handleKey so they hand focus to the input (if a panel held it)
		// and apply the edit in the same keystroke. Every other key keeps
		// the attach view's swallowing behavior.
		return m.handleKey(msg)
	}
	return m, nil
}

// handleAttachMouse handles left-button press/motion/release over the attach
// view while it owns the main area (issue #207): content lines are computed
// against the attach viewport's own YOffset — the "── attached: … ──" header
// included — and the selection lives in the attachSel* fields, so selecting
// attached text never highlights, rebuilds, or copies the hidden transcript
// underneath. Mirrors the transcript path in handleMouse; every step re-runs
// syncAttachedContent so the highlight follows the drag.
func (m *model) handleAttachMouse(ev mouseEvent) (tea.Model, tea.Cmd) {
	if m.attached == nil {
		return m, nil
	}
	// Same measured chrome as the transcript path: the attach viewport starts
	// below the header bar's rendered rows (viewportRows), never a hardcoded 2.
	vpRowStart, _ := m.viewportRows()
	contentLine := m.attached.vp.YOffset() + (ev.Y - vpRowStart)
	col := ev.X
	if col < 0 {
		col = 0
	}
	var dragCmd tea.Cmd // set by press/motion; returned at the end
	switch ev.Action {
	case mousePress:
		if ev.Ctrl && m.attachSelAnchorLine >= 0 {
			// Extend (or shrink) the existing selection to the clicked
			// position, mirroring the transcript's ctrl+click behavior.
			m.attachSelEndLine = contentLine
			m.attachSelEndCol = col
			m.attachSelDragging = true
			m.attachSelText = m.attachSelectionText()
			m.syncAttachedContent()
			setMouseDragMode(true)
			m.dragResetPending = true
			m.dragResetGen++
			dragCmd = dragResetCmd(m.dragResetGen)
			break
		}
		// A panel click clears the panel selection (the panels stay visible
		// while attached); the transcript's own selection is deliberately
		// left untouched — it belongs to the hidden view and reappears on
		// detach (issue #207's regression requirement).
		m.clearPanelSelection()
		m.attachSelAnchorLine = contentLine
		m.attachSelAnchorCol = col
		m.attachSelEndLine = -1
		m.attachSelEndCol = 0
		m.attachSelDragging = false
		m.attachSelText = ""
		m.syncAttachedContent()
		setMouseDragMode(true)
		m.dragResetPending = true
		m.dragResetGen++
		dragCmd = dragResetCmd(m.dragResetGen)
	case mouseMotion:
		if m.attachSelAnchorLine >= 0 {
			m.attachSelDragging = true
			m.attachSelEndLine = contentLine
			m.attachSelEndCol = col
			m.syncAttachedContent()
			m.dragResetGen++
			dragCmd = dragResetCmd(m.dragResetGen) // reschedule: release hasn't arrived yet
		}
	case mouseRelease:
		m.dragResetPending = false
		setMouseDragMode(false)
		if m.attachSelAnchorLine < 0 {
			break
		}
		if contentLine == m.attachSelAnchorLine && col == m.attachSelAnchorCol {
			// A click, not a drag: clear the zero-length selection.
			m.clearAttachSelection()
			m.syncAttachedContent()
			return m, nil
		}
		m.attachSelEndLine = contentLine
		m.attachSelEndCol = col
		m.attachSelText = m.attachSelectionText()
		if cmd := m.copyOnSelectRelease(m.attachSelText); cmd != nil {
			m.clearAttachSelection()
			dragCmd = cmd
		}
		m.syncAttachedContent()
	}
	return m, dragCmd
}

// handleBackgroundPanelClick runs the background panel's action (ADR-0047):
// a double click attaches the live view of the clicked job/shell row — the
// cadence (single = deferred focus, this attach without moving focus) lives
// in panelClickAction, so the handler is a pure action.
func (m *model) handleBackgroundPanelClick(lineIdx int) tea.Cmd {
	var jobs []local.Job
	if m.agents.backgroundMgr != nil {
		jobs = m.agents.backgroundMgr.Jobs()
	}
	shells := local.BackgroundShells()
	// The row→target mapping comes from backgroundPanelLayout — the same
	// layout the renderer draws, recomputed here rather than cached, so a
	// job or shell that started or finished between the last render and
	// this click can't shift the mapping out of sync (ADR-0064: the panel
	// merges jobs and shells).
	rows := backgroundPanelLayout(jobs, shells, backgroundPanelInner)
	if lineIdx < 0 || lineIdx >= len(rows) {
		return nil
	}
	row := rows[lineIdx]
	var live *livebuf.Buffer
	var label string
	switch row.kind {
	case bgRowJob:
		if row.jobIdx >= len(jobs) {
			return nil
		}
		j := jobs[row.jobIdx]
		label, live = fmt.Sprintf("%s (%s)", j.Label, j.Status), j.Live
	case bgRowShell:
		if row.shellIdx >= len(shells) {
			return nil
		}
		s := shells[row.shellIdx]
		buf, ok := local.ShellLive(s.ID)
		if !ok {
			return nil
		}
		label, live = fmt.Sprintf("%s (%s)", s.Command, s.StatusLabel()), buf
	default:
		return nil
	}
	if row.kind == bgRowShell {
		return m.startAttach(attachShell, shells[row.shellIdx].ID, label, live)
	}
	return m.startAttach(attachBackground, jobs[row.jobIdx].ID, label, live)
}

// handleWorkflowPanelClick is handleBackgroundPanelClick's workflow
// counterpart: a double click attaches the workflow's live buffer (the TUI
// runs at most one active workflow, m.workflowState). Pure action — the
// click cadence lives in panelClickAction.
func (m *model) handleWorkflowPanelClick() tea.Cmd {
	if m.workflowState == nil {
		return nil
	}
	label := m.workflowState.WorkflowName
	if label == "" {
		label = m.workflowState.Task
	}
	return m.startAttach(attachWorkflow, "", label, m.workflowState.LiveBuffer())
}
