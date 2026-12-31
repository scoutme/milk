package main

import (
	"bytes"
	"encoding/json"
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
}
