package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/state"
)

func TestParseRemapCWD(t *testing.T) {
	t.Run("empty is nil", func(t *testing.T) {
		m, err := parseRemapCWD(nil)
		if err != nil || m != nil {
			t.Fatalf("got %v, %v; want nil, nil", m, err)
		}
	})

	t.Run("single pair", func(t *testing.T) {
		m, err := parseRemapCWD([]string{"/home/a/milk=/home/b/milk"})
		if err != nil {
			t.Fatal(err)
		}
		if m["/home/a/milk"] != "/home/b/milk" {
			t.Fatalf("got %v", m)
		}
	})

	t.Run("multiple pairs", func(t *testing.T) {
		m, err := parseRemapCWD([]string{"a=1", "b=2"})
		if err != nil {
			t.Fatal(err)
		}
		if len(m) != 2 || m["a"] != "1" || m["b"] != "2" {
			t.Fatalf("got %v", m)
		}
	})

	t.Run("value containing equals stays intact", func(t *testing.T) {
		m, err := parseRemapCWD([]string{"/old=/new=x"})
		if err != nil {
			t.Fatal(err)
		}
		if m["/old"] != "/new=x" {
			t.Fatalf("got %q", m["/old"])
		}
	})

	for _, bad := range []string{"noequals", "=only-new", "  =x", "old="} {
		if _, err := parseRemapCWD([]string{bad}); err == nil {
			t.Errorf("parseRemapCWD(%q): want error", bad)
		}
	}
}

func TestFormatExportSummary(t *testing.T) {
	res := state.ExportResult{
		Path: "/tmp/backup.tar.gz",
		Manifest: state.Manifest{
			BundleVersion: state.BundleVersion,
			Counts:        state.Counts{Sessions: 2, MemoryFiles: 1, Sidecars: 1, ArchiveLines: 3, Config: true},
			Files:         []state.FileEntry{{Path: "a"}, {Path: "b"}},
		},
	}

	var buf bytes.Buffer
	if err := formatExportSummary(&buf, res, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"2 session(s)", "1 memory file(s)", "3 archive line(s)", "config.json", "bundle v1", "2 member(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	if err := formatExportSummary(&buf, res, true); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("json output invalid: %v", err)
	}
}

func TestFormatImportSummary(t *testing.T) {
	res := state.ImportResult{
		SessionsAdded: 3, SessionsSkipped: 1, PerceptsAdded: 5,
		ArchiveAppended: 2, ConfigImported: true,
		Warnings: []string{"config warning"},
	}
	var buf bytes.Buffer
	if err := formatImportSummary(&buf, res, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"Imported 3 session(s)", "+5 percept(s)", "2 archive line(s)", "config.json imported", "warning: config warning"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	res.DryRun = true
	if err := formatImportSummary(&buf, res, false); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), "Would import") {
		t.Errorf("dry-run verb missing: %q", buf.String())
	}

	buf.Reset()
	if err := formatImportSummary(&buf, res, true); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("json output invalid: %v", err)
	}
}

// resetStateFlags returns the state commands' package-level flag vars to
// their zero values: cobra binds flags to those vars and pflag does not
// reset unmentioned flags between Execute calls, so each RunE test starts
// from a clean slate.
func resetStateFlags() {
	stateExportOut, stateExportIncludeConfig, stateExportJSON = "", false, false
	stateImportDryRun, stateImportForce, stateImportConfig, stateImportJSON = false, false, false, false
	stateImportRemap = nil
}

// TestStateCmdsRunE drives the cobra RunE bodies end to end (the blocks
// codecov flagged on PR #612): a real export into a bundle, an import of
// it, and every refusal path. MILK_CONFIG_ROOT keeps the run off the real
// home.
func TestStateCmdsRunE(t *testing.T) {
	resetStateFlags()
	defer resetStateFlags()

	// A minimal but real state root to export from.
	src := t.TempDir()
	for rel, content := range map[string]string{
		"config.json":        `{"agent":"a"}`,
		"memory/global.json": `{"percepts":[]}`,
		"sessions/s1.json":   `{"id":"s1","name":"one","cwd":"/w","history":[]}`,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, filepath.FromSlash(rel))), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MILK_CONFIG_ROOT", src)

	// Export happy path: positional destination. (cobra redirects
	// Command.Execute() to the root, so the args carry the full subcommand
	// path on rootCmd — the real CLI surface, hooks included.)
	dest := filepath.Join(t.TempDir(), "bundle.tar.gz")
	rootCmd.SetArgs([]string{"state", "export", dest})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("export: %v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Errorf("bundle not written: %v", err)
	}

	// No destination at all: refused before anything runs.
	resetStateFlags()
	rootCmd.SetArgs([]string{"state", "export"})
	if err := rootCmd.Execute(); err == nil {
		t.Error("export with no destination must fail")
	}

	// Destination in a missing directory: the Export error surfaces.
	resetStateFlags()
	rootCmd.SetArgs([]string{"state", "export", filepath.Join(t.TempDir(), "no-such-dir", "x.tar.gz")})
	if err := rootCmd.Execute(); err == nil {
		t.Error("export into a missing directory must fail")
	}

	// Import happy path into a fresh root.
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	resetStateFlags()
	rootCmd.SetArgs([]string{"state", "import", dest})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("import: %v", err)
	}

	// Malformed --remap-cwd: refused before the bundle is read.
	resetStateFlags()
	rootCmd.SetArgs([]string{"state", "import", dest, "--remap-cwd", "bad"})
	if err := rootCmd.Execute(); err == nil {
		t.Error("bad --remap-cwd must fail")
	}

	// Missing bundle: the Import error surfaces.
	resetStateFlags()
	rootCmd.SetArgs([]string{"state", "import", filepath.Join(t.TempDir(), "nope.tar.gz")})
	if err := rootCmd.Execute(); err == nil {
		t.Error("missing bundle must fail")
	}
}
