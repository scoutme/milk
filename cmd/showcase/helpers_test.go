package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

func TestShellQuote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/tmp/plain", "'/tmp/plain'"},
		{"", "''"},
		{"/tmp/it's", `'/tmp/it'\''s'`},
		{"a'b'c", `'a'\''b'\''c'`},
	}
	for _, c := range cases {
		if got := shellQuote(c.in); got != c.want {
			t.Errorf("shellQuote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSessionHint(t *testing.T) {
	kept := sessionHint(true, "showcase-1")
	if !strings.Contains(kept, `"showcase-1"`) || !strings.Contains(kept, "kept") {
		t.Errorf("keep hint = %q", kept)
	}
	if strings.Contains(kept, "-keep") {
		t.Errorf("keep hint must not suggest -keep: %q", kept)
	}
	killed := sessionHint(false, "showcase-2")
	if !strings.Contains(killed, `"showcase-2"`) || !strings.Contains(killed, "killed") || !strings.Contains(killed, "-keep") {
		t.Errorf("kill hint = %q", killed)
	}
}

func TestMustLookPath(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	if p := mustLookPath("sh"); p == "" {
		t.Errorf("mustLookPath(sh) = empty, want a path")
	}
	if p := mustLookPath("definitely-not-a-real-binary-9f3a"); p != "" {
		t.Errorf("mustLookPath(missing) = %q, want empty fallback", p)
	}
}

func TestResolveMilk(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "milk")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Explicit flag wins.
	got, err := resolveMilk(fake)
	if err != nil || got != fake {
		t.Errorf("resolveMilk(flag) = %q, %v; want %q", got, err, fake)
	}

	// 2. Missing flag value is an error (with the absolute path in it).
	if _, err := resolveMilk(filepath.Join(dir, "nope")); err == nil || !strings.Contains(err.Error(), "milk binary") {
		t.Errorf("resolveMilk(missing flag) err = %v, want 'milk binary ...'", err)
	}

	// 3. MILK_BIN fallback when the flag is empty.
	t.Setenv("MILK_BIN", fake)
	got, err = resolveMilk("")
	if err != nil || got != fake {
		t.Errorf("resolveMilk(MILK_BIN) = %q, %v; want %q", got, err, fake)
	}

	// 4. PATH lookup when neither flag nor MILK_BIN is set.
	t.Setenv("MILK_BIN", "")
	t.Setenv("PATH", dir)
	got, err = resolveMilk("")
	if err != nil || got != fake {
		t.Errorf("resolveMilk(PATH) = %q, %v; want %q", got, err, fake)
	}

	// 5. Nothing anywhere → build-hint error.
	t.Setenv("PATH", filepath.Join(dir, "empty"))
	if _, err := resolveMilk(""); err == nil || !strings.Contains(err.Error(), "task build") {
		t.Errorf("resolveMilk(empty) err = %v, want 'task build' hint", err)
	}
}

// minimalManifest writes a valid showcase manifest and returns its path.
func minimalManifest(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "showcase.yaml")
	yaml := `name: t
output: out.gif
launch: "--new"
margin: 1.5
terminal:
  cols: 80
  rows: 24
beats:
  - id: b1
    steps:
      - key: Enter
`
	if err := os.WriteFile(p, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The preflight-free prefix of run(): manifest loading, beat filtering and
// margin validation all happen before the tmux availability check, so these
// are deterministic without any external tool.
func TestRunEarlyErrors(t *testing.T) {
	t.Run("missing manifest", func(t *testing.T) {
		err := run(runOpts{manifestPath: filepath.Join(t.TempDir(), "nope.yaml")})
		if err == nil || !strings.Contains(err.Error(), "reading showcase manifest") {
			t.Errorf("err = %v, want manifest read error", err)
		}
	})

	t.Run("invalid manifest yaml", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "bad.yaml")
		if err := os.WriteFile(p, []byte("beats: [\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := run(runOpts{manifestPath: p})
		if err == nil || !strings.Contains(err.Error(), "parsing showcase manifest") {
			t.Errorf("err = %v, want parse error", err)
		}
	})

	t.Run("margin below 1", func(t *testing.T) {
		err := run(runOpts{manifestPath: minimalManifest(t), marginOverride: 0.5})
		if err == nil || !strings.Contains(err.Error(), "must be >= 1") {
			t.Errorf("err = %v, want margin>=1 error", err)
		}
	})

	t.Run("unknown beat id", func(t *testing.T) {
		err := run(runOpts{manifestPath: minimalManifest(t), beats: "ghost"})
		if err == nil || !strings.Contains(err.Error(), "unknown beat id") {
			t.Errorf("err = %v, want unknown-beat error", err)
		}
	})
}

func TestRunSeedOnly(t *testing.T) {
	// Preflight runs before the seed-only branch: tmux always, vhs for any
	// run that is not -tape-only/-verify (even -seed-only — see note below).
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	if _, err := exec.LookPath("vhs"); err != nil {
		t.Skip("vhs not available (seed-only still passes the vhs preflight)")
	}

	tmp := t.TempDir()
	fakeMilk := filepath.Join(tmp, "milk")
	if err := os.WriteFile(fakeMilk, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	srcConfig := filepath.Join(tmp, "config.json")
	if err := os.WriteFile(srcConfig, []byte(`{"agents":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	plot := filepath.Join(tmp, "plot")
	manifest := filepath.Join(tmp, "showcase.yaml")
	yaml := `name: seedtest
output: out.gif
launch: "--new"
margin: 1.5
workdir: ` + plot + `
terminal:
  cols: 80
  rows: 24
beats:
  - id: b1
    steps:
      - key: Enter
`
	if err := os.WriteFile(manifest, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := run(runOpts{
		manifestPath: manifest, milkBin: fakeMilk, srcConfig: srcConfig,
		seedOnly: true, session: "showcase-test",
	}); err != nil {
		t.Fatalf("seed-only run: %v", err)
	}
	// The seed root must exist beside the workdir; the active root removed.
	if fi, err := os.Stat(plot + "-seed"); err != nil || !fi.IsDir() {
		t.Errorf("seed root missing: %v", err)
	}
	if _, err := os.Stat(plot + "-root"); !os.IsNotExist(err) {
		t.Errorf("active root should be cleared, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(plot+"-seed", "config.json")); err != nil {
		t.Errorf("clean config not written into seed root: %v", err)
	}
}

func TestRunDeriveLoadError(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	err := run(runOpts{derive: "no-such-session-id"})
	if err == nil || !strings.Contains(err.Error(), "derive: load session no-such-session-id") {
		t.Errorf("err = %v, want derive load error", err)
	}
}

func TestRunDeriveSuccess(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)

	// Record a session with one human-typed local turn.
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "derive-src-1"
	body := `{
  "id": "` + id + `",
  "cwd": "` + root + `",
  "created_at": "2024-01-01T00:00:00Z",
  "last_used": "` + nowRFC3339() + `",
  "history": [
    {"role": "user", "agent": "primary", "content": "hello world"}
  ]
}`
	if err := os.WriteFile(filepath.Join(sessions, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "derived.yaml")
	if err := run(runOpts{derive: id, deriveOut: out}); err != nil {
		t.Fatalf("runDerive: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read derived manifest: %v", err)
	}
	s := string(data)
	if !strings.Contains(s, "replay_session") {
		t.Errorf("derived manifest missing replay_session:\n%s", s)
	}
	if !strings.Contains(s, "hello world") {
		t.Errorf("derived manifest missing the typed turn:\n%s", s)
	}
}

func TestRunDeriveBadOutPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "derive-src-2"
	body := `{"id":"` + id + `","cwd":"` + root + `","last_used":"` + nowRFC3339() + `","history":[{"role":"user","agent":"primary","content":"type this"}]}`
	if err := os.WriteFile(filepath.Join(sessions, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// derive-out points into a non-existent directory → write error.
	err := run(runOpts{derive: id, deriveOut: filepath.Join(t.TempDir(), "missing-dir", "x.yaml")})
	if err == nil || !strings.Contains(err.Error(), "derive: write") {
		t.Errorf("err = %v, want derive write error", err)
	}
}
