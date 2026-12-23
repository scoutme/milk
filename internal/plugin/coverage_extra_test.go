package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallRecordSource(t *testing.T) {
	cases := []struct {
		kind string
		want SourceKind
	}{
		{"github", SourceGitHub},
		{"git-subdir", SourceGitSubdir},
		{"url", SourceURL},
		{"npm", SourceNPM},
		{"relative", SourceRelative},
		{"something-else", SourceRelative}, // unknown → relative default
	}
	for _, tc := range cases {
		r := InstallRecord{Kind: tc.kind, Repo: "o/r", URL: "https://x", Path: "./p", Package: "pkg", Ref: "main", SHA: "abc"}
		got := r.source()
		if got.Kind != tc.want {
			t.Errorf("Kind %q → %v, want %v", tc.kind, got.Kind, tc.want)
		}
		if got.Repo != "o/r" || got.Ref != "main" || got.SHA != "abc" || got.Package != "pkg" || got.Path != "./p" {
			t.Errorf("fields not carried over: %+v", got)
		}
	}
}

func TestMarketplaceString(t *testing.T) {
	m := Marketplace{Name: "minicut", Plugins: make([]MarketPlugin, 4)}
	if got := m.String(); got != "minicut (4 plugins)" {
		t.Errorf("String() = %q", got)
	}
}

func TestLoadInstalls_Errors(t *testing.T) {
	dir := t.TempDir()
	// Missing file → empty record set, no error.
	in, err := LoadInstalls(filepath.Join(dir, "absent.json"))
	if err != nil || len(in.Records) != 0 {
		t.Fatalf("missing: (%v, %v)", in, err)
	}
	// Corrupt JSON → error.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadInstalls(bad); err == nil || !strings.Contains(err.Error(), "plugin-installs.json") {
		t.Errorf("corrupt: %v", err)
	}
	// Read error (path is a directory) → error.
	if _, err := LoadInstalls(dir); err == nil {
		t.Error("directory as installs path must error")
	}
}

func TestInstallsSave_Error(t *testing.T) {
	// Path inside a nonexistent directory → write fails.
	in := &Installs{Path: filepath.Join(t.TempDir(), "gone", "installs.json"), Records: map[string]InstallRecord{}}
	if err := in.Save(); err == nil {
		t.Error("Save into missing dir must fail")
	}
	// Success path: file lands with a trailing newline.
	dir := t.TempDir()
	ok := &Installs{Path: filepath.Join(dir, "i.json"), Records: map[string]InstallRecord{"p": {Name: "p"}}}
	if err := ok.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(ok.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Error("Save must append a trailing newline")
	}
	var m map[string]InstallRecord
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("saved file not valid JSON: %v", err)
	}
}

func TestUpdatePlugin_MissingRecord(t *testing.T) {
	in := &Installs{Path: filepath.Join(t.TempDir(), "i.json"), Records: map[string]InstallRecord{}}
	if _, _, err := UpdatePlugin(context.Background(), nil, "ghost", t.TempDir(), t.TempDir(), in); err == nil || !strings.Contains(err.Error(), "no install record") {
		t.Errorf("missing record: %v", err)
	}
}

func TestUpdatePlugin_RefetchesFromRecord(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(makeTarGz(t, claudePackage))
	}))
	defer srv.Close()
	client := &http.Client{Transport: rewriteTransport{srv.Listener.Addr().String()}}

	pluginsDir := filepath.Join(t.TempDir(), "plugins")
	dataRoot := filepath.Join(t.TempDir(), "data")
	in, err := LoadInstalls(filepath.Join(t.TempDir(), "installs.json"))
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Kind: SourceGitHub, Repo: "lliu56/minicut-skills", Ref: "main"}
	if _, _, err := InstallPlugin(context.Background(), client, src, "lliu56/minicut-skills", pluginsDir, dataRoot, in); err != nil {
		t.Fatalf("install: %v", err)
	}
	// Now update through the recorded source.
	p, warns, err := UpdatePlugin(context.Background(), client, "minicut", pluginsDir, dataRoot, in)
	if err != nil {
		t.Fatalf("UpdatePlugin: %v", err)
	}
	if p.Manifest.Name != "minicut" {
		t.Errorf("updated name = %q", p.Manifest.Name)
	}
	_ = warns
	// The record survives the update.
	if _, ok := in.Records["minicut"]; !ok {
		t.Error("record lost after update")
	}
}

func TestCopyTree_SkipsSymlinksAndErrors(t *testing.T) {
	src := t.TempDir()
	dest := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "f.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "sub", "f.txt"), filepath.Join(src, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := copyTree(src, dest); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "sub", "f.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("copied file = %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "link")); err == nil {
		t.Error("symlink must not be copied")
	}
	// Missing source → walk error propagates.
	if err := copyTree(filepath.Join(src, "absent"), dest); err == nil {
		t.Error("missing source must error")
	}
}

func TestLoadAgents_LoaderBranches(t *testing.T) {
	// agents/ exists but is a regular file → warning, no agents.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "agents"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &Plugin{Root: root}
	p.loadAgents()
	if len(p.Agents) != 0 || len(p.Warnings) == 0 || !strings.Contains(p.Warnings[0], "not a directory") {
		t.Fatalf("agents-as-file: agents=%d warnings=%v", len(p.Agents), p.Warnings)
	}

	// Oversized agent file → warning.
	root2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root2, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	big := "---\nname: big\ndescription: d\n---\n" + strings.Repeat("x", maxAgentFileBytes)
	if err := os.WriteFile(filepath.Join(root2, "agents", "big.md"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	// Frontmatter present but invalid → warning.
	if err := os.WriteFile(filepath.Join(root2, "agents", "bad.md"), []byte("---\nname: BAD Name\ndescription: d\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	// No frontmatter → silent skip.
	if err := os.WriteFile(filepath.Join(root2, "agents", "README.md"), []byte("just prose"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2 := &Plugin{Root: root2}
	p2.loadAgents()
	if len(p2.Agents) != 0 {
		t.Errorf("expected no valid agents, got %d", len(p2.Agents))
	}
	joined := strings.Join(p2.Warnings, "\n")
	if !strings.Contains(joined, "larger than") {
		t.Errorf("oversized warning missing: %v", p2.Warnings)
	}
	if !strings.Contains(joined, "skipped") || !strings.Contains(joined, "bad.md") {
		t.Errorf("invalid frontmatter warning missing: %v", p2.Warnings)
	}
}

func TestLoadCommands_LoaderBranches(t *testing.T) {
	root := t.TempDir()
	cmdDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(filepath.Join(cmdDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Nested directory → warning.
	// Non-.md and hidden files → silent skip.
	for name, body := range map[string]string{
		"notes.txt":   "not markdown",
		".hidden.md":  "---\nname: h\ndescription: d\n---\nb",
		"bad.md":      "---\nkey: [unclosed\n---\nbody", // frontmatter present, invalid YAML
		"nodesc.md":   "---\nargument-hint: [scope]\n---\n# Heading\n\nSome prose line.\n",
		"empty.md":    "---\nargument-hint: none\n---\n# Only headings\n> quote\n",
		"longdesc.md": "---\nargument-hint: x\n---\n" + strings.Repeat("y", 100) + "\n",
	} {
		if err := os.WriteFile(filepath.Join(cmdDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Oversized command → warning.
	big := "---\ndescription: d\n---\n" + strings.Repeat("z", maxCommandBytes)
	if err := os.WriteFile(filepath.Join(cmdDir, "big.md"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &Plugin{Root: root}
	p.loadCommands()
	joined := strings.Join(p.Warnings, "\n")
	if !strings.Contains(joined, "nested command directories") {
		t.Errorf("nested dir warning missing: %v", p.Warnings)
	}
	if !strings.Contains(joined, "bad.md") || !strings.Contains(joined, "invalid YAML frontmatter") {
		t.Errorf("invalid frontmatter warning missing: %v", p.Warnings)
	}
	if !strings.Contains(joined, "unreadable or oversized") {
		t.Errorf("oversized warning missing: %v", p.Warnings)
	}
	// nodesc.md: description derived from body prose; empty.md: fallback;
	// longdesc.md: truncated description from firstBodyLine.
	if len(p.Commands) != 3 {
		t.Fatalf("commands = %d want 3 (nodesc, empty, longdesc): %+v", len(p.Commands), p.Commands)
	}
	byName := map[string]Command{}
	for _, c := range p.Commands {
		byName[c.Name] = c
	}
	if c, ok := byName["nodesc"]; !ok || c.Description != "Some prose line." {
		t.Errorf("nodesc description = %+v", c)
	}
	if c, ok := byName["empty"]; !ok || c.Description != "plugin command" {
		t.Errorf("empty description fallback = %+v", c)
	}
	if c, ok := byName["longdesc"]; !ok || len([]rune(c.Description)) > 72 || !strings.HasSuffix(c.Description, "…") {
		t.Errorf("longdesc not truncated: %+v", c)
	}
}

func TestLoadMCP_NotRegularFile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "mcp.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := &Plugin{Root: root, Manifest: Manifest{Schema: SchemaPlugin}}
	p.loadMCP()
	if !p.MCPDisabled {
		t.Error("directory mcp.json must disable MCP")
	}
	if len(p.Warnings) == 0 || !strings.Contains(strings.Join(p.Warnings, "\n"), "mcp.json") {
		t.Errorf("warning missing: %v", p.Warnings)
	}

	// Unparseable mcp.json → whole-file disable.
	root2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(root2, "mcp.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2 := &Plugin{Root: root2, Manifest: Manifest{Schema: SchemaPlugin}}
	p2.loadMCP()
	if !p2.MCPDisabled || p2.MCP != nil {
		t.Errorf("invalid mcp.json: disabled=%v mcp=%v", p2.MCPDisabled, p2.MCP)
	}
}

func TestYamlHintStringAndToolsList(t *testing.T) {
	if got := yamlHintString("plain"); got != "plain" {
		t.Errorf("scalar hint = %q", got)
	}
	if got := yamlHintString([]any{"scope", "file"}); got != "[scope, file]" {
		t.Errorf("list hint = %q", got)
	}
	if got := yamlHintString([]any{}); got != "" {
		t.Errorf("empty list hint = %q", got)
	}
	if got := yamlHintString(42); got != "" {
		t.Errorf("non-string hint = %q", got)
	}
	if got := yamlHintString([]any{1, "x"}); got != "[x]" {
		t.Errorf("mixed list hint = %q", got)
	}
}

func TestDownloadSource_UnsupportedKindAndNPMBranches(t *testing.T) {
	ctx := context.Background()
	if _, err := downloadSource(ctx, http.DefaultClient, Source{Kind: SourceRelative}); err == nil {
		t.Error("unsupported kind must error")
	}

	// NPM: metadata without dist.tarball.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every rewritten request is npm metadata; no dist.tarball in it.
		_, _ = w.Write([]byte(`{"name":"pkg"}`))
	}))
	defer srv.Close()
	client := &http.Client{Transport: rewriteTransport{srv.Listener.Addr().String()}}
	if _, err := downloadSource(ctx, client, Source{Kind: SourceNPM, Package: "pkg"}); err == nil || !strings.Contains(err.Error(), "no dist.tarball") {
		t.Errorf("npm missing tarball: %v", err)
	}

	// NPM: metadata is not valid JSON.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer srv2.Close()
	client2 := &http.Client{Transport: rewriteTransport{srv2.Listener.Addr().String()}}
	if _, err := downloadSource(ctx, client2, Source{Kind: SourceNPM, Package: "pkg"}); err == nil {
		t.Error("npm invalid metadata must error")
	}
}

func TestArchiveEndpoint_Errors(t *testing.T) {
	if _, err := archiveEndpoint(Source{URL: "://bad"}); err == nil {
		t.Error("unparseable URL must error")
	}
	if _, err := archiveEndpoint(Source{URL: "http://github.com/o/r"}); err == nil || !strings.Contains(err.Error(), "only https") {
		t.Errorf("non-https: %v", err)
	}
	if _, err := archiveEndpoint(Source{URL: "https://unknown.example/o/r.git"}); err == nil || !strings.Contains(err.Error(), "unsupported host") {
		t.Errorf("unknown host: %v", err)
	}
	if _, err := archiveEndpoint(Source{URL: "https://github.com/onlyowner"}); err == nil || !strings.Contains(err.Error(), "owner/repo") {
		t.Errorf("ownerless github URL: %v", err)
	}
	// Valid github mapping.
	got, err := archiveEndpoint(Source{URL: "https://github.com/o/r.git", Ref: "v1"})
	if err != nil {
		t.Fatalf("valid mapping: %v", err)
	}
	if got != "https://api.github.com/repos/o/r/tarball/v1" {
		t.Errorf("endpoint = %q", got)
	}
}

func TestFetchTo_RelativeSourceRejected(t *testing.T) {
	if _, err := FetchTo(context.Background(), nil, Source{Kind: SourceRelative, Path: "./x"}, t.TempDir()); err == nil {
		t.Error("relative source must be rejected")
	}
	// nil client + unsupported kind: downloadSource errors before any network.
	if _, err := FetchTo(context.Background(), nil, Source{}, t.TempDir()); err == nil {
		t.Error("zero source kind must error")
	}
}
