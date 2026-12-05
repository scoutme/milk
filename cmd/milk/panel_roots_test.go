package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- id qualification (issue #501) ---

func TestSplitRootID(t *testing.T) {
	single := &model{st: &interactiveState{cwd: "/w"}}
	// Single-root never parses: a cwd file may legitimately be named "r1:…".
	if idx, rest := single.splitRootID("r1:src/main.go"); idx != 0 || rest != "r1:src/main.go" {
		t.Errorf("single-root split = (%d, %q), want (0, id) unparsed", idx, rest)
	}
	if idx, rest := single.splitRootID("wt:"); idx != 0 || rest != "wt:" {
		t.Errorf("single-root sentinel split = (%d, %q)", idx, rest)
	}

	multi := &model{st: &interactiveState{cwd: "/w"}, panelExtraRoots: []string{"/w/lib"}}
	cases := []struct {
		id    string
		idx   int
		rest  string
		pures string // expected rest when the id must stay unparsed
	}{
		{"r1:src/main.go", 1, "src/main.go", ""},
		{"r0:go.mod", 0, "go.mod", ""},
		{"r0:wt:", 0, "wt:", ""},
		{"wt:", 0, "wt:", ""},
		{"addroot:", 0, "addroot:", ""},
		{"r2:dead", 0, "r2:dead", "r2:dead"}, // out of range → unparsed
		{"rx:dead", 0, "rx:dead", "rx:dead"},
		{"r1dead", 0, "r1dead", "r1dead"},
		{"r:", 0, "r:", "r:"},
		{"", 0, "", ""},
	}
	for _, c := range cases {
		want := c.rest
		if c.pures != "" {
			want = c.pures
		}
		if idx, rest := multi.splitRootID(c.id); idx != c.idx || rest != want {
			t.Errorf("splitRootID(%q) = (%d, %q), want (%d, %q)", c.id, idx, rest, c.idx, want)
		}
	}
}

func TestRootLabel(t *testing.T) {
	if got := rootLabel("/w", "/w"); got != "." {
		t.Errorf("cwd label = %q, want %q", got, ".")
	}
	if got := rootLabel("/w/lib", "/w"); got != "lib" {
		t.Errorf("child label = %q, want %q", got, "lib")
	}
	if got := rootLabel("/w/sub/deep", "/w"); got != "sub/deep" {
		t.Errorf("nested label = %q, want %q", got, "sub/deep")
	}
	// A sibling resolves relatively — short and unambiguous in the panel.
	if got := rootLabel("/w/../other", "/w"); got != "../other" && got != "other" {
		// filepath.Rel may clean this differently across platforms; accept
		// any relative form, reject absolute.
		if filepath.IsAbs(got) {
			t.Errorf("sibling label = %q, want a relative form", got)
		}
	}
	// A far root: relative when it resolves, absolute never fails on Unix.
	if got := rootLabel("/other/root", "/w"); strings.HasPrefix(got, "/") && got != "/other/root" {
		t.Errorf("unexpected label %q", got)
	}
}

func TestExpansionKey(t *testing.T) {
	single := &model{st: &interactiveState{cwd: "/w"}}
	if got := single.expansionKey(0, "cmd/"); got != "cmd/" {
		t.Errorf("single-root expansion key = %q, want bare %q", got, "cmd/")
	}
	multi := &model{st: &interactiveState{cwd: "/w"}, panelExtraRoots: []string{"/w/lib"}}
	if got := multi.expansionKey(1, "cmd/"); got != "r1:cmd/" {
		t.Errorf("multi-root expansion key = %q, want %q", got, "r1:cmd/")
	}
	// The prefix carries no "/", so the depth heuristic still sees the
	// qualified key exactly like the bare one.
	if got := multi.expansionKey(1, "cmd/milk/"); strings.Count(got, "/") != 2 {
		t.Errorf("qualified key %q must keep the depth-2 slash count", got)
	}
}

func TestProjectMentionPath(t *testing.T) {
	single := &model{st: &interactiveState{cwd: "/w"}}
	if got := single.projectMentionPath("README.md"); got != "README.md" {
		t.Errorf("single-root mention = %q, want the bare path", got)
	}

	// root1 lives under the cwd → mention stays cwd-relative.
	under := &model{st: &interactiveState{cwd: "/w"}, panelExtraRoots: []string{"/w/lib"}}
	if got := under.projectMentionPath("r1:src/a.go"); got != "lib/src/a.go" {
		t.Errorf("under-cwd mention = %q, want %q", got, "lib/src/a.go")
	}
	// root0 in multi-root mode → the bare root-local path (byte-identical
	// to single-root mentions).
	if got := under.projectMentionPath("r0:README.md"); got != "README.md" {
		t.Errorf("root0 mention = %q, want %q", got, "README.md")
	}

	// root1 outside the cwd → absolute (a ../ chain would not resolve
	// through the @-index the same way).
	outside := &model{st: &interactiveState{cwd: "/w"}, panelExtraRoots: []string{"/other/root"}}
	if got := outside.projectMentionPath("r1:src/a.go"); got != "/other/root/src/a.go" {
		t.Errorf("outside mention = %q, want the absolute path", got)
	}
}

// --- /root command ---

func rootTestModel(cwd string) *model {
	m := dragTestModel()
	m.st.cwd = cwd
	return m
}

func TestRootCmd_AddRemoveList(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	m := rootTestModel(base)

	// add
	updated, _ := m.handleRootCmd("add sub")
	mm := updated.(model)
	if len(mm.panelExtraRoots) != 1 || mm.panelExtraRoots[0] != sub {
		t.Fatalf("after add: roots = %v, want [%s]", mm.panelExtraRoots, sub)
	}

	// dedupe
	updated, _ = mm.handleRootCmd("add sub")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != 1 {
		t.Errorf("duplicate add grew the list: %v", mm.panelExtraRoots)
	}

	// the cwd itself is refused
	updated, _ = mm.handleRootCmd("add .")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != 1 {
		t.Errorf("adding the cwd was accepted: %v", mm.panelExtraRoots)
	}

	// a file is refused
	f := filepath.Join(base, "f.txt")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	updated, _ = mm.handleRootCmd("add f.txt")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != 1 {
		t.Errorf("adding a file was accepted: %v", mm.panelExtraRoots)
	}

	// cap: panelRootMax total (cwd included)
	for i := 0; i < 3; i++ {
		d := filepath.Join(base, "d"+string(rune('a'+i)))
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		updated, _ = mm.handleRootCmd("add " + filepath.Base(d))
		mm = updated.(model)
	}
	if len(mm.panelExtraRoots) != panelRootMax-1 {
		t.Fatalf("after filling the cap: %d roots, want %d", len(mm.panelExtraRoots), panelRootMax-1)
	}
	oneMore := filepath.Join(base, "overflow")
	if err := os.Mkdir(oneMore, 0o755); err != nil {
		t.Fatal(err)
	}
	updated, _ = mm.handleRootCmd("add overflow")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != panelRootMax-1 {
		t.Errorf("cap exceeded: %d roots", len(mm.panelExtraRoots))
	}

	// remove by path
	updated, _ = mm.handleRootCmd("remove " + sub)
	mm = updated.(model)
	if len(mm.panelExtraRoots) != panelRootMax-2 {
		t.Errorf("remove by path: %v", mm.panelExtraRoots)
	}

	// remove by index (1-based into the extras as listed)
	updated, _ = mm.handleRootCmd("remove 1")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != panelRootMax-3 {
		t.Errorf("remove by index: %v", mm.panelExtraRoots)
	}

	// index 0 (the session cwd) is never removable
	updated, _ = mm.handleRootCmd("remove 0")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != panelRootMax-3 {
		t.Errorf("removing root 0 changed the list: %v", mm.panelExtraRoots)
	}

	// an unknown root is a no-op
	updated, _ = mm.handleRootCmd("remove /does/not/exist")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != panelRootMax-3 {
		t.Errorf("removing an unknown root changed the list: %v", mm.panelExtraRoots)
	}

	// list shows the roots with the cwd marked
	updated, _ = mm.handleRootCmd("list")
	mm = updated.(model)
	out := mm.transcript.String()
	if !strings.Contains(out, "(session cwd)") {
		t.Errorf("list output missing the cwd marker:\n%s", out)
	}
	if !strings.Contains(out, rootLabel(mm.panelExtraRoots[0], base)) {
		t.Errorf("list output missing an extra root:\n%s", out)
	}
}

func TestRootCmd_AddAcceptsAtPathAndTilde(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	m := rootTestModel(base)
	// The @-sigil form the textarea's path completion produces (same rule
	// as /open) must resolve like the bare path.
	updated, _ := m.handleRootCmd("add @sub")
	mm := updated.(model)
	if len(mm.panelExtraRoots) != 1 || mm.panelExtraRoots[0] != sub {
		t.Errorf("@-path add: roots = %v, want [%s]", mm.panelExtraRoots, sub)
	}

	// "~" expands to the home directory.
	home := t.TempDir()
	t.Setenv("HOME", home)
	homeSub := filepath.Join(home, "proj")
	if err := os.Mkdir(homeSub, 0o755); err != nil {
		t.Fatal(err)
	}
	updated, _ = mm.handleRootCmd("add ~/proj")
	mm = updated.(model)
	if len(mm.panelExtraRoots) != 2 || mm.panelExtraRoots[1] != homeSub {
		t.Errorf("~/ add: roots = %v, want second %s", mm.panelExtraRoots, homeSub)
	}
}

// --- persistence (folder-bound panel state, ADR-0078) ---

func TestPanelRoots_PersistRoundTrip(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	path := filepath.Join(t.TempDir(), "state.json")

	m := rootTestModel(base)
	m.rememberPanelState = true
	m.panelStatePath = path
	m.panelStateFolder = base
	m.panelExtraRoots = []string{sub, outside}
	if err := m.savePanelState(); err != nil {
		t.Fatalf("savePanelState: %v", err)
	}

	// The under-cwd root is stored relative; the outside root absolute.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f panelStateFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Roots) != 2 {
		t.Fatalf("persisted roots = %v, want 2 entries", f.Roots)
	}
	if f.Roots[0] != "sub" {
		t.Errorf("under-cwd root stored as %q, want the relative %q", f.Roots[0], "sub")
	}
	if f.Roots[1] != outside {
		t.Errorf("outside root stored as %q, want the absolute %q", f.Roots[1], outside)
	}

	// Load resolves both back to the same absolute paths.
	m2 := rootTestModel(base)
	m2.loadPanelState(path)
	if len(m2.panelExtraRoots) != 2 || m2.panelExtraRoots[0] != sub || m2.panelExtraRoots[1] != outside {
		t.Errorf("round trip roots = %v, want [%s %s]", m2.panelExtraRoots, sub, outside)
	}

	// A stored "." (the cwd) is never re-added as an extra root.
	f.Roots = []string{".", "sub"}
	data, _ = json.Marshal(f)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	m3 := rootTestModel(base)
	m3.loadPanelState(path)
	if len(m3.panelExtraRoots) != 1 || m3.panelExtraRoots[0] != sub {
		t.Errorf("cwd entry handling: roots = %v", m3.panelExtraRoots)
	}
}

// --- multi-root rendering ---

func TestBuildProjectTreeSections_MultiRoot(t *testing.T) {
	m := &model{st: &interactiveState{cwd: "/w"}, panelExtraRoots: []string{"/w/lib"}}
	m.projectFiles = []string{"a.go", "cmd/main.go"}
	m.projectExtraFiles = map[string]projectRootFiles{
		"/w/lib": {root: "/w/lib", files: []string{"b.go", "cmd/tool.go"}},
	}
	// Collapse only root1's cmd/ — root0's stays at its default (open).
	m.projectExpanded = map[string]bool{"r1:cmd/": false}
	m.rebuildProjectTree()

	plain := treePlain(m.projectLines)
	joined := strings.Join(plain, "\n")
	for _, want := range []string{"⌂ .", "⌂ lib", "+ add root…"} {
		if !strings.Contains(joined, want) {
			t.Errorf("multi-root lines missing %q:\n%s", want, joined)
		}
	}

	// Qualified ids: root0's rows carry r0:, root1's r1:.
	idSet := map[string]bool{}
	for _, id := range m.projectIDs {
		idSet[id] = true
	}
	for _, want := range []string{"r0:a.go", "r1:b.go", "r0:cmd/main.go", "r1:d:cmd/", addRootID} {
		if !idSet[want] {
			t.Errorf("multi-root ids missing %q (got %v)", want, m.projectIDs)
		}
	}

	// Expansion isolation: root0's cmd/ is open (child visible), root1's is
	// collapsed (child absent).
	if !idSet["r0:cmd/main.go"] {
		t.Errorf("root0 cmd/ should stay open, ids = %v", m.projectIDs)
	}
	if idSet["r1:cmd/tool.go"] {
		t.Errorf("root1 cmd/ should be collapsed, ids = %v", m.projectIDs)
	}
	// The heading rows and the add-root row are non-interactive.
	for i, id := range m.projectIDs {
		if strings.HasPrefix(plain[i], "⌂ ") && id != "" {
			t.Errorf("heading row %d (%q) must not carry an id", i, id)
		}
	}
}

func TestProjectSections_SingleRootUnchanged(t *testing.T) {
	// Single-root rendering stays byte-identical: no headings, bare ids.
	m := &model{st: &interactiveState{cwd: "/w"}}
	m.projectFiles = []string{"a.go"}
	m.rebuildProjectTree()
	plain := treePlain(m.projectLines)
	joined := strings.Join(plain, "\n")
	if strings.Contains(joined, "⌂") {
		t.Errorf("single-root panel must not show root headings:\n%s", joined)
	}
	for _, id := range m.projectIDs {
		if id != "" && id != addRootID && strings.HasPrefix(id, "r0:") {
			t.Errorf("single-root id %q must stay bare", id)
		}
	}
}

// --- click routing resolves the owning root ---

func TestProjectPanelClick_MultiRoot_PreviewsOwningRoot(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(dirA, "f.txt"), []byte("CONTENT-A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "f.txt"), []byte("CONTENT-B"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := rootTestModel(dirA)
	m.panelExtraRoots = []string{dirB}
	m.projectFiles = []string{"f.txt"}
	m.projectExtraFiles = map[string]projectRootFiles{
		dirB: {root: dirB, files: []string{"f.txt"}},
	}
	m.rebuildProjectTree()

	idx := -1
	for i, id := range m.projectIDs {
		if id == "r1:f.txt" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("r1:f.txt row not found in ids %v", m.projectIDs)
	}
	if cmd := m.handleProjectPanelClick(idx); cmd == nil || m.attached == nil {
		t.Fatalf("root1 file click should attach a preview (cmd=%v attached=%v)", cmd != nil, m.attached != nil)
	}
	snap := m.attached.buf.Snapshot()
	if !strings.Contains(snap, "CONTENT-B") {
		t.Errorf("preview resolved the wrong root — missing CONTENT-B:\n%s", snap)
	}
	if strings.Contains(snap, "CONTENT-A") {
		t.Errorf("preview leaked root0's file:\n%s", snap)
	}
}

func TestProjectPanelClick_AddRootRow_InsertsCommand(t *testing.T) {
	m := rootTestModel(t.TempDir())
	m.projectFiles = []string{"a.go"}
	m.rebuildProjectTree()

	idx := -1
	for i, id := range m.projectIDs {
		if id == addRootID {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("add-root row not found in ids %v", m.projectIDs)
	}
	if cmd := m.handleProjectPanelClick(idx); cmd != nil {
		t.Errorf("add-root click should not attach a preview, got %v", cmd)
	}
	if got := m.ta.Value(); !strings.Contains(got, "/root add ") {
		t.Errorf("add-root click must pre-fill the command in the input, got %q", got)
	}
}

// --- git panel multi-root ---

func TestGitSectionViews_MultiRoot(t *testing.T) {
	m := &model{st: &interactiveState{cwd: "/w"}, panelExtraRoots: []string{"/w/lib"}}
	m.gitRows = gitRowsFixture()
	m.gitBranch = "main"
	m.gitDirty = 2
	m.gitExtraSections = map[string]gitRootSection{
		"/w/lib": {root: "/w/lib", rows: gitRowsFixture(), branch: "dev", dirty: 1},
	}

	views := m.gitSectionViews()
	if len(views) != 2 {
		t.Fatalf("got %d section views, want 2", len(views))
	}
	if views[0].label != "." || views[0].prefix != "r0:" {
		t.Errorf("cwd view = %+v, want label %q prefix %q", views[0], ".", "r0:")
	}
	if views[1].label != "lib" || views[1].prefix != "r1:" || views[1].branch != "dev" {
		t.Errorf("extra view = %+v, want label %q prefix %q branch %q", views[1], "lib", "r1:", "dev")
	}

	lines, ids := buildGitPanelLinesMulti(views, gitPanelInner)
	joined := strings.Join(treePlain(lines), "\n")
	for _, want := range []string{"⌂ .", "⌂ lib"} {
		if !strings.Contains(joined, want) {
			t.Errorf("multi-root git panel missing heading %q:\n%s", want, joined)
		}
	}
	idSet := map[string]bool{}
	for _, id := range ids {
		idSet[id] = true
	}
	// Each root's header routes to its own working tree; hashes are
	// prefixed so two repos with the same commit can't collide.
	if !idSet["r0:worktree"] || !idSet["r1:worktree"] {
		t.Errorf("worktree ids = %v, want both r0:worktree and r1:worktree", ids)
	}
	if !idSet["r0:"+gitRowsFixture()[0].Commit.Hash] {
		t.Errorf("commit ids must carry the root prefix, got %v", ids)
	}

	// A root outside a repo keeps its one-line note under the heading.
	m.gitExtraSections["/w/lib"] = gitRootSection{root: "/w/lib", err: "not a git repository"}
	views = m.gitSectionViews()
	lines, _ = buildGitPanelLinesMulti(views, gitPanelInner)
	joined = strings.Join(treePlain(lines), "\n")
	if !strings.Contains(joined, "not a git repository") {
		t.Errorf("non-repo root missing its note:\n%s", joined)
	}
}

func TestHandleGitPanelClick_MultiRoot_RoutesToOwningRoot(t *testing.T) {
	repo := twoFileRepo(t)
	plain := t.TempDir() // not a git repository
	m := rootTestModel(plain)
	m.panelExtraRoots = []string{repo}
	m.gitExtraSections = map[string]gitRootSection{
		repo: {root: repo, rows: gitRowsFixture(), branch: "main"},
	}
	views := m.gitSectionViews()
	m.gitLines, m.gitIDs = buildGitPanelLinesMulti(views, gitPanelInner)

	// r1:worktree → repo's working tree (succeeds).
	idx := -1
	for i, id := range m.gitIDs {
		if id == "r1:worktree" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("r1:worktree not found in %v", m.gitIDs)
	}
	if cmd := m.handleGitPanelClick(idx); cmd == nil || m.attached == nil {
		t.Fatalf("repo worktree click should attach (cmd=%v attached=%v)", cmd != nil, m.attached != nil)
	}
	// Multi-root labels name their root — two working trees are otherwise
	// indistinguishable in the attach view.
	if !strings.HasPrefix(m.attached.label, "working tree (") {
		t.Errorf("label = %q, want a root-qualified %q", m.attached.label, "working tree (<root>)")
	}

	// r0:worktree on a non-repo cwd → error, no attachment.
	m2 := rootTestModel(plain)
	m2.panelExtraRoots = []string{repo}
	m2.gitLines, m2.gitIDs = buildGitPanelLinesMulti(m2.gitSectionViews(), gitPanelInner)
	before := m2.attached
	for i, id := range m2.gitIDs {
		if id == "r0:worktree" {
			if cmd := m2.handleGitPanelClick(i); cmd != nil {
				t.Errorf("non-repo worktree click should not attach, got %v", cmd)
			}
			break
		}
	}
	if m2.attached != before {
		t.Errorf("non-repo worktree click must leave the attach view alone")
	}
}

// --- fetch plumbing ---

func TestRefreshProjectCmd_ExtraRoots(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(dirB, "b.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	msg := refreshProjectCmd(dirA, dirB)()
	pdm, ok := msg.(projectDataMsg)
	if !ok {
		t.Fatalf("msg = %T, want projectDataMsg", msg)
	}
	if pdm.files == nil {
		t.Errorf("cwd files = nil, want a (possibly empty) listing")
	}
	if len(pdm.extra) != 1 {
		t.Fatalf("extra = %v, want one entry", pdm.extra)
	}
	e := pdm.extra[0]
	if e.root != dirB {
		t.Errorf("extra root = %q, want %q", e.root, dirB)
	}
	if e.files == nil {
		t.Errorf("extra files = nil (would render loading forever)")
	}
	found := false
	for _, f := range e.files {
		if f == "b.txt" {
			found = true
		}
	}
	if !found {
		t.Errorf("extra listing %v missing b.txt", e.files)
	}
}

func TestRefreshGitCmd_ExtraRoots(t *testing.T) {
	gitAvailable(t)
	repo := twoFileRepo(t)
	plain := t.TempDir() // definitive "not a git repository"
	msg := refreshGitCmd(plain, repo)()
	g, ok := msg.(gitDataMsg)
	if !ok {
		t.Fatalf("msg = %T, want gitDataMsg", msg)
	}
	if g.transient {
		t.Errorf("a non-repo cwd is definitive, not transient")
	}
	if g.err == "" {
		t.Errorf("non-repo cwd should carry an err line")
	}
	if len(g.extra) != 1 {
		t.Fatalf("extra = %v, want one section", g.extra)
	}
	s := g.extra[0]
	if s.root != repo {
		t.Errorf("extra root = %q, want %q", s.root, repo)
	}
	if s.err != "" || s.transient {
		t.Errorf("repo section = %+v, want a healthy graph", s)
	}
	if len(s.rows) == 0 {
		t.Errorf("repo section has no commits")
	}
}

func TestMergeGitExtraSections(t *testing.T) {
	m := &model{panelExtraRoots: []string{"/a"}}
	good := gitRootSection{root: "/a", rows: gitRowsFixture(), branch: "main"}
	m.gitExtraSections = map[string]gitRootSection{"/a": good}

	// A transient probe failure never overwrites the last good snapshot.
	if changed := m.mergeGitExtraSections([]gitRootSection{{root: "/a", transient: true}}); changed {
		t.Errorf("transient merge reported a change")
	}
	if got := m.gitExtraSections["/a"]; got.branch != "main" || len(got.rows) == 0 {
		t.Errorf("transient overwrote the snapshot: %+v", got)
	}

	// A healthy update lands and reports the change.
	if changed := m.mergeGitExtraSections([]gitRootSection{{root: "/a", rows: gitRowsFixture(), branch: "dev"}}); !changed {
		t.Errorf("healthy merge reported no change")
	}
	if got := m.gitExtraSections["/a"]; got.branch != "dev" {
		t.Errorf("healthy update not applied: %+v", got)
	}

	// Roots removed while the fetch was in flight are pruned, not resurrected.
	m.panelExtraRoots = nil
	if changed := m.mergeGitExtraSections(nil); !changed {
		t.Errorf("pruning reported no change")
	}
	if len(m.gitExtraSections) != 0 {
		t.Errorf("stale sections not pruned: %v", m.gitExtraSections)
	}
}
