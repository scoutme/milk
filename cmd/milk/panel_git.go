package main

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	tea "charm.land/bubbletea/v2"

	"github.com/scoutme/milk/internal/livebuf"
)

// Git graph panel (issue #206, ADR-0066): the repo's branch/commit graph,
// lanes laid out in code from `git log` plumbing (see gitgraph.go), the
// current branch and dirty count on top. Click a commit to preview its
// summary and diff in the main area, or the branch/status header itself for
// the working tree's complete local state (status + diff vs HEAD).

const gitPanelWidth = 33 // 32 inner + 1 right scrollbar column
const gitPanelInner = 32

// renderGitPanel / renderGitPanelScrollbar — see renderSidePanel.
func (m *model) renderGitPanel(h int) string {
	return m.renderSidePanel(regionGit, h)
}

func (m *model) renderGitPanelScrollbar(h int) string {
	return m.renderSidePanelScrollbar(regionGit, h)
}

// buildGitPanelLines renders the panel: title, branch header, then one graph
// row per commit. Returns lines and one ID per line ("" except commit rows,
// which carry the full hash).
func buildGitPanelLines(rows []gitGraphLine, branch string, dirty int, gitErr string, inner int) (lines, ids []string) {
	lines = append(lines, panelTitleLine("git", regionGit, inner))
	ids = append(ids, "")
	lines = append(lines, "")
	ids = append(ids, "")

	switch {
	case gitErr != "":
		lines = append(lines, dim("  "+gitErr))
		ids = append(ids, "")
		lines = append(lines, dim("  (a git repo is required)"))
		ids = append(ids, "")
		return lines, ids
	case rows == nil:
		lines = append(lines, dim("  (loading…)"))
		ids = append(ids, "")
		return lines, ids
	case len(rows) == 0:
		lines = append(lines, dim("  (no commits)"))
		ids = append(ids, "")
		return lines, ids
	}

	head := "⎇ " + branch
	if dirty > 0 {
		head += red(fmt.Sprintf(" ✎%d", dirty))
	} else {
		head += dim(" clean")
	}
	lines = append(lines, head)
	// The header line is clickable too: worktreeID routes it to the working-
	// tree preview instead of gitShow (handleGitPanelClick). Never hex, so it
	// can't collide with a commit hash.
	ids = append(ids, worktreeID)
	lines = append(lines, "")
	ids = append(ids, "")

	for _, r := range rows {
		line := gitRowLine(r, inner)
		lines = append(lines, line)
		ids = append(ids, r.Commit.Hash)
	}
	return lines, ids
}

// gitSectionView is one root's slice of the git panel (issue #501).
type gitSectionView struct {
	label  string // heading text; "" = no heading row (single-root)
	prefix string // "r<idx>:" row-id qualifier; "" in single-root
	rows   []gitGraphLine
	branch string
	dirty  int
	err    string
}

// gitSectionViews assembles the render sections for the current roots: the
// cwd from the legacy single-root fields, each extra root from its last good
// fetch (absent = loading) (issue #501).
func (m *model) gitSectionViews() []gitSectionView {
	if !m.multiRoot() {
		return []gitSectionView{{rows: m.gitRows, branch: m.gitBranch, dirty: m.gitDirty, err: m.gitErr}}
	}
	roots := m.panelRoots()
	cwd := m.sessionCwd()
	out := make([]gitSectionView, 0, len(roots))
	for i, r := range roots {
		s := gitSectionView{label: rootLabel(r, cwd), prefix: m.rootQual(i)}
		if i == 0 {
			s.rows, s.branch, s.dirty, s.err = m.gitRows, m.gitBranch, m.gitDirty, m.gitErr
		} else if e, ok := m.gitExtraSections[r]; ok {
			s.rows, s.branch, s.dirty, s.err = e.rows, e.branch, e.dirty, e.err
		}
		out = append(out, s)
	}
	return out
}

// buildGitPanelLinesMulti renders the git panel for several roots (issue
// #501): one section per root under its own header row (path + branch + dirty
// count), the header doubling as that root's working-tree click target.
// Roots outside a repo keep their one-line note under the heading; unfetched
// roots show (loading…).
func buildGitPanelLinesMulti(sections []gitSectionView, inner int) (lines, idsL, idsR []string) {
	lines = append(lines, panelTitleLine("git", regionGit, inner))
	idsL, idsR = append(idsL, ""), append(idsR, "")
	lines = append(lines, "")
	idsL, idsR = append(idsL, ""), append(idsR, "")
	if len(sections) >= 2 {
		// Side-by-side roots (review of the first cut): each repo is a
		// column in the doubled panel — both graphs visible at once.
		colW := (inner - 1) / 2
		l, li := renderGitSection(sections[0], colW)
		r, ri := renderGitSection(sections[1], inner-colW-1)
		gl, gli, gri := gridZip(l, li, r, ri, colW, inner)
		lines = append(lines, gl...)
		idsL = append(idsL, gli...)
		idsR = append(idsR, gri...)
		return lines, idsL, idsR
	}
	if len(sections) == 1 {
		l, li := renderGitSection(sections[0], inner)
		lines = append(lines, l...)
		idsL = append(idsL, li...)
	}
	return lines, idsL, idsR
}

// renderGitSection builds one repo's column: its error/loading/branch
// heading and its graph rows at the given column width.
func renderGitSection(s gitSectionView, inner int) (lines, ids []string) {
	switch {
	case s.err != "":
		lines = append(lines, rootHeadingRow(s.label, inner))
		ids = append(ids, "")
		lines = append(lines, dim("  "+s.err))
		ids = append(ids, "")
	case s.rows == nil:
		lines = append(lines, rootHeadingRow(s.label, inner))
		ids = append(ids, "")
		lines = append(lines, dim("  (loading…)"))
		ids = append(ids, "")
	default:
		// Repo header: path + branch + dirty, clickable → this root's
		// working tree (prefix + worktreeID routes through
		// handleGitPanelClick to workingTreePreview(root)).
		lines = append(lines, gitRootHeading(s.label, s.branch, s.dirty, inner))
		ids = append(ids, s.prefix+worktreeID)
		if len(s.rows) == 0 {
			lines = append(lines, dim("  (no commits)"))
			ids = append(ids, "")
			return lines, ids
		}
		lines = append(lines, "")
		ids = append(ids, "")
		for _, r := range s.rows {
			lines = append(lines, gitRowLine(r, inner))
			ids = append(ids, s.prefix+r.Commit.Hash)
		}
	}
	return lines, ids
}

// gitRootHeading renders the multi-root repo header: "<house> <label> ⎇
// <branch> <dirty>", fitted to the panel width (the renderer's final
// ansi.Truncate is the backstop for a very long branch name).
// gitRootHeading renders one root's repo header (label, branch, status),
// budgeted by *display* width: wide runes (✎) and the old rune-count math
// used to overshoot the column and shift the grid gutter. The label
// shrinks before the branch, and nothing beats the budget.
func gitRootHeading(label, branch string, dirty int, inner int) string {
	status := " clean"
	styledStatus := dim(status)
	if dirty > 0 {
		status = fmt.Sprintf(" ✎%d", dirty)
		styledStatus = red(status)
	}
	width := func(lbl, br string) int {
		return ansi.StringWidth("⌂ " + lbl + " ⎇ " + br + status)
	}
	lbl := label
	for lbl != "" && width(lbl, branch) > inner {
		lbl = string([]rune(lbl)[:len([]rune(lbl))-1])
	}
	for branch != "" && width(lbl, branch) > inner {
		branch = string([]rune(branch)[:len([]rune(branch))-1])
	}
	out := stylePanelSection.Render("⌂ "+lbl) + " ⎇ " + branch
	return out + styledStatus
}

// rebuildGitLines recomputes the cached git-panel lines from current state,
// stamping recency (ADR-0089) when the drawn content actually changed —
// shared by the poll handler and /root mutations so both count as content
// changes (a new root section IS a change in what the panel would draw).
func (m *model) rebuildGitLines() {
	inner := m.panelInnerOf(regionGit)
	var newLines, newIDs, newIDsRight []string
	if m.multiRoot() {
		newLines, newIDs, newIDsRight = buildGitPanelLinesMulti(m.gitSectionViews(), inner)
	} else {
		newLines, newIDs = buildGitPanelLines(m.gitRows, m.gitBranch, m.gitDirty, m.gitErr, inner)
	}
	if m.gitLines != nil && !slices.Equal(newLines, m.gitLines) {
		m.stampPanelActivity(regionGit)
	}
	m.gitLines, m.gitIDs, m.gitIDsRight = newLines, newIDs, newIDsRight
}

// gitLoadingLines renders the pre-first-message frame for the git panel —
// pure (the View path must not mutate state), multi-root aware. Loading
// rows carry no ids, so the grid's right column is discarded here.
func (m *model) gitLoadingLines() ([]string, []string) {
	if m.multiRoot() {
		lines, idsL, _ := buildGitPanelLinesMulti(m.gitSectionViews(), m.panelInnerOf(regionGit))
		return lines, idsL
	}
	return buildGitPanelLines(nil, "", 0, "", m.panelInnerOf(regionGit))
}

// gitRowLine renders one graph row: the lane prefix, short hash, subject and
// (when it fits) the decorations.
func gitRowLine(r gitGraphLine, inner int) string {
	prefixW := utf8.RuneCountInString(r.Prefix)
	budget := inner - prefixW - 1
	if budget < 8 {
		budget = 8
	}
	subject := r.Commit.Subject
	if decor := strings.TrimSpace(r.Commit.Decor); decor != "" {
		// Decorations only when the subject still fits after them.
		decorW := utf8.RuneCountInString(decor) + 1
		if utf8.RuneCountInString(subject)+decorW <= budget-8 {
			subject = subject + " " + decor
		}
	}
	maxW := budget - 8 // reserve for " " + 7-char hash + " "
	if w := utf8.RuneCountInString(subject); w > maxW {
		subject = string([]rune(subject)[:max(maxW-1, 1)]) + "…"
	}
	return dim(r.Prefix+" ") + dim(r.Commit.Short) + " " + subject
}

// worktreeID marks the branch/status header line as clickable: its click
// previews the working tree's complete local state (gitStatusShort + the
// diff vs HEAD). Deliberately not hex — gitShow rejects it as a hash, so
// the sentinel can never leak into a git command.
const worktreeID = "worktree"

// handleGitPanelClick previews the clicked commit's summary and diff in the
// main area (attach view). The branch/status header (worktreeID) previews
// the working tree's complete local state instead.
func (m *model) handleGitPanelClick(lineIdx, cell int) tea.Cmd {
	id := m.gitCellID(lineIdx, cell)
	if id == "" {
		return nil
	}
	// Multi-root ids carry "r<idx>:"; single-root ids are bare (splitRootID
	// only parses in multi-root mode), so both resolve to root0 = cwd there.
	idx, rest := m.splitRootID(id)
	root := m.rootPath(idx)
	if root == "" {
		root = m.sessionCwd()
	}
	if rest == worktreeID {
		out, err := workingTreePreview(root)
		if err != nil {
			m.notify("git status failed: "+err.Error(), "")
			return nil
		}
		buf := livebuf.New(gitShowMaxBytes + 1024)
		buf.Append([]byte(out))
		return m.startAttach(attachPreview, "", m.attachRootLabel("working tree", idx), buf)
	}
	out, err := gitShow(root, rest)
	if err != nil {
		m.notify("git show failed: "+err.Error(), "")
		return nil
	}
	buf := livebuf.New(gitShowMaxBytes + 1024)
	buf.Append([]byte(out))
	short := rest
	if len(short) > 7 {
		short = short[:7]
	}
	return m.startAttach(attachPreview, "", "commit "+short, buf)
}

// --- refresh plumbing ---

// projectDataMsg carries a fresh file listing for the project panel.
type projectDataMsg struct {
	files     []string
	truncated bool
	// extra carries the roots beyond the session cwd (issue #501); a root
	// whose index hasn't built yet keeps files nil = loading.
	extra []projectRootFiles
}

// gitDataMsg carries a fresh graph for the git panel.
type gitDataMsg struct {
	rows   []gitGraphLine
	branch string
	dirty  int
	err    string
	// transient marks a retryable probe failure (timeout mid-checkout,
	// lock contention, killed process): not a statement about the repo, so
	// the handler keeps the last good snapshot instead of rendering it —
	// never as "not a git repository" (gitErrDefinitive defines the split).
	transient bool
	// extra carries the roots beyond the session cwd (issue #501); each
	// section owns its transient flag, so one root's retryable probe
	// failure never hides another root's good snapshot.
	extra []gitRootSection
}

// panelDataPollInterval is how often the project/git panels refresh their
// data while open ("live-ish" per the issue — on-tick refresh rather than
// fsnotify).
const panelDataPollInterval = 3 * time.Second

func projectPollTick() tea.Cmd {
	return tea.Tick(panelDataPollInterval, func(time.Time) tea.Msg {
		return projectRefreshMsg{}
	})
}

func gitPollTick() tea.Cmd {
	return tea.Tick(panelDataPollInterval, func(time.Time) tea.Msg {
		return gitRefreshMsg{}
	})
}

type projectRefreshMsg struct{}
type gitRefreshMsg struct{}

// refreshProjectCmd fetches the cwd's and every extra root's file listing off
// the UI goroutine (the first build can take a while; later ones are the
// index's cached snapshot — one directory per root, ADR-0057). The 3s panel
// tick (issue #347) feeds this continuously while the panel is open; extra
// roots arrive in msg.extra keyed by their absolute path (issue #501).
func refreshProjectCmd(cwd string, extraRoots ...string) tea.Cmd {
	return func() tea.Msg {
		// Every root fetches concurrently: each get() waits up to 2s for a
		// first build, and serializing would stack that per root against a
		// 3s tick — issue #501's perf contract keeps the whole refresh
		// inside one poll interval. Order is restored after the wait.
		roots := append([]string{cwd}, extraRoots...)
		snaps := make([]*fileSnapshot, len(roots))
		var wg sync.WaitGroup
		for i, r := range roots {
			wg.Add(1)
			go func(i int, r string) {
				defer wg.Done()
				snaps[i] = indexFor(r).get(2 * time.Second)
			}(i, r)
		}
		wg.Wait()

		msg := projectDataMsg{}
		if snap := snaps[0]; snap != nil {
			var files []string
			for _, e := range snap.entries {
				if !strings.HasSuffix(e.path, "/") {
					files = append(files, e.path)
				}
			}
			if files == nil {
				// Non-nil empty for a scanned-but-fileless folder: the builder's
				// nil is the "loading" sentinel, an empty slice means "no files".
				files = []string{}
			}
			msg.files, msg.truncated = files, snap.truncated
		}
		// The cwd's snapshot may still be building — extras land
		// independently so one slow index never starves the other roots.
		for i, r := range extraRoots {
			e := projectRootFiles{root: r}
			if rs := snaps[i+1]; rs != nil {
				var ef []string
				for _, en := range rs.entries {
					if !strings.HasSuffix(en.path, "/") {
						ef = append(ef, en.path)
					}
				}
				if ef == nil {
					ef = []string{}
				}
				e.files, e.truncated = ef, rs.truncated
			}
			msg.extra = append(msg.extra, e)
		}
		return msg
	}
}

// refreshGitCmd fetches the graph off the UI goroutine (git runs a few
// processes per refresh — one per root now, issue #501). A transient failure
// never becomes panel content: the handler keeps the last good snapshot (or
// the loading row before the first success) and the next 3s poll re-probes.
// The cwd's transient flag stays message-level (its fields are the legacy
// top-level ones); each extra root carries its own inside msg.extra.
func refreshGitCmd(cwd string, extraRoots ...string) tea.Cmd {
	return func() tea.Msg {
		// Parallel like the project fetch: gitLog's 3s timeout per root
		// must not serialize into 4x3s against the 3s tick (issue #501).
		roots := append([]string{cwd}, extraRoots...)
		results := make([]gitDataMsg, len(roots))
		var wg sync.WaitGroup
		for i, r := range roots {
			wg.Add(1)
			go func(i int, r string) {
				defer wg.Done()
				results[i] = fetchGitSection(r)
			}(i, r)
		}
		wg.Wait()

		msg := results[0]
		// The cwd's transient flag stays message-level (its fields are the
		// legacy top-level ones); each extra root carries its own in extra.
		transient := msg.transient
		msg.transient = false
		for i, r := range extraRoots {
			s := results[i+1]
			msg.extra = append(msg.extra, gitRootSection{
				root: r, rows: s.rows, branch: s.branch, dirty: s.dirty,
				err: s.err, transient: s.transient,
			})
		}
		msg.transient = transient
		return msg
	}
}

// fetchGitSection runs gitLog for one root and maps the result onto the
// message fields. A retryable failure (timeout mid-checkout, lock contention,
// killed process) sets transient instead of err — never panel content.
func fetchGitSection(root string) gitDataMsg {
	commits, branch, dirty, err := gitLog(root)
	if err != nil && transientGitErr(err) {
		return gitDataMsg{transient: true}
	}
	msg := gitDataMsg{rows: layoutGraph(commits), branch: branch, dirty: dirty}
	if err != nil {
		msg.err = gitErrText(err)
		return msg
	}
	if commits != nil && len(commits) == 0 {
		msg.rows = []gitGraphLine{} // fresh repo: "(no commits)" — layoutGraph(nil) would read as "loading…"
	}
	return msg
}

// gitErrText maps a *definitive* git failure (gitErrDefinitive) to a stable
// panel line; transient failures never reach it.
func gitErrText(err error) string {
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return "git is not installed"
	}
	return "not a git repository"
}
