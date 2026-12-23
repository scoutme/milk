package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mainRan records whether main() has been invoked: it redefines the flag
// set on every call and would panic on a second call in the same process.
var mainRan bool

// requireShowcaseTools skips when the full preflight toolchain (tmux + vhs)
// is incomplete. Only runs whose opts are neither verify nor tape-only reach
// the vhs preflight check — those (and any test that brings its own fake via
// vhsBin) should use requireTmux instead so they still run on CI, where vhs
// is not installed.
func requireShowcaseTools(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	if _, err := exec.LookPath("vhs"); err != nil {
		t.Skip("vhs not available")
	}
}

// requireTmux skips only when tmux is missing. Tests behind it either never
// reach the vhs preflight (verify / -tape-only runs) or supply their own
// fake vhs binary — so they are safe on CI images without vhs installed.
func requireTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
}

// writeFakeMilk writes an executable stand-in for the milk binary: the
// showcase only ever launches it in tmux and watches the pane, so a shell
// script that prints the two readiness markers is a faithful subject.
func writeFakeMilk(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "milk")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	// readyMilk prints the startup header marker then the status marker —
	// exactly what openLive polls for (StartupWaitText, StatusWaitText).
	readyMilk = "#!/bin/sh\necho 'ctrl+o palette'\necho 'role: primary'\n"
	// silentMilk boots nothing observable: every readiness wait times out.
	silentMilk = "#!/bin/sh\nexit 0\n"
)

// liveManifest writes a manifest whose workdir is an absolute temp dir
// (so run() never joins against the invocation cwd) with a single beat
// that sends one Enter — no waits, so a fake subject completes instantly.
// Returns the manifest path and the workdir.
func liveManifest(t *testing.T) (manifest, workdir string) {
	t.Helper()
	dir := t.TempDir()
	workdir = filepath.Join(dir, "plot")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest = filepath.Join(dir, "showcase.yaml")
	yaml := `name: extra
output: out.gif
launch: "--new"
margin: 1.5
workdir: ` + workdir + `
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
	return manifest, workdir
}

// writeSrcConfig writes the minimal source config every full run copies
// into its clean cal/seed roots.
func writeSrcConfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"agents":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// ---- preflight errors ------------------------------------------------------

// PATH without tmux fails the very first preflight check.
func TestRunPreflightTmuxMissing(t *testing.T) {
	t.Setenv("PATH", "")
	err := run(runOpts{
		manifestPath: minimalManifest(t),
		verify:       true,
	})
	if err == nil || !strings.Contains(err.Error(), "tmux not found") {
		t.Fatalf("err = %v, want tmux-not-found preflight error", err)
	}
}

// A PATH with tmux but no vhs fails the recording preflight (a run that is
// neither -tape-only nor -verify still needs vhs).
func TestRunPreflightVHSMissing(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not available")
	}
	bin := t.TempDir()
	if err := os.Symlink(tmux, filepath.Join(bin, "tmux")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	err = run(runOpts{
		manifestPath: minimalManifest(t),
		milkBin:      writeFakeMilk(t, readyMilk),
	})
	if err == nil || !strings.Contains(err.Error(), "vhs not found") {
		t.Fatalf("err = %v, want vhs-not-found preflight error", err)
	}
}

// A bad -milk value dies at resolveMilk, after both preflight checks.
func TestRunResolveMilkPreflight(t *testing.T) {
	requireTmux(t)
	err := run(runOpts{
		manifestPath: minimalManifest(t),
		milkBin:      filepath.Join(t.TempDir(), "no-such-milk"),
		verify:       true,
	})
	if err == nil || !strings.Contains(err.Error(), "milk binary") {
		t.Fatalf("err = %v, want resolveMilk error", err)
	}
}

// srcConfig == "" resolves through config.Dir (MILK_CONFIG_ROOT); the
// seed-only branch then fails on the missing config.json inside that root.
func TestRunSrcConfigRootMissingConfig(t *testing.T) {
	requireShowcaseTools(t)
	root := t.TempDir() // no config.json inside
	t.Setenv("MILK_CONFIG_ROOT", root)
	err := run(runOpts{
		manifestPath: minimalManifest(t),
		milkBin:      writeFakeMilk(t, readyMilk),
		seedOnly:     true,
	})
	if err == nil || !strings.Contains(err.Error(), "reading config") {
		t.Fatalf("err = %v, want MaterializeSeed config-read error", err)
	}
}

// No resolvable state root (empty HOME, no MILK_CONFIG_ROOT) fails the
// srcConfig fallback instead of guessing a path.
func TestRunNoStateRoot(t *testing.T) {
	requireShowcaseTools(t)
	t.Setenv("HOME", "")
	t.Setenv("MILK_CONFIG_ROOT", "")
	err := run(runOpts{
		manifestPath: minimalManifest(t),
		milkBin:      writeFakeMilk(t, readyMilk),
	})
	if err == nil || !strings.Contains(err.Error(), "no milk state root resolves") {
		t.Fatalf("err = %v, want state-root resolution error", err)
	}
}

// ---- verify runner ---------------------------------------------------------

// Full -verify pass against a fake subject: preflight, clean config, seeds,
// session default (session == ""), Verify's report and the success return.
func TestRunVerifySuccess(t *testing.T) {
	requireTmux(t)
	manifest, _ := liveManifest(t)
	err := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, readyMilk),
		srcConfig:       writeSrcConfig(t),
		verify:          true,
		beats:           "b1",
		marginOverride:  1.5,
		timeoutOverride: 3 * time.Second,
	})
	if err != nil {
		t.Fatalf("verify run: %v", err)
	}
}

// A -verify run whose subject never paints the readiness markers fails at
// openLive: the error carries the report-less Verify error plus the
// session hint line.
func TestRunVerifyFailure(t *testing.T) {
	requireTmux(t)
	manifest, _ := liveManifest(t)
	err := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, silentMilk),
		srcConfig:       writeSrcConfig(t),
		verify:          true,
		timeoutOverride: time.Second,
		session:         "showcase-vfail",
	})
	if err == nil {
		t.Fatal("verify with silent subject: want error, got nil")
	}
	if !strings.Contains(err.Error(), "did not become ready") {
		t.Errorf("err = %v, want readiness-timeout error", err)
	}
	if !strings.Contains(err.Error(), "-keep to inspect") {
		t.Errorf("err = %v, want session-hint line", err)
	}
}

// ---- calibrate + tape-only -------------------------------------------------

// Full -tape-only run: calibrate the beats, materialize the record roots,
// write the tape, then stop before the vhs recording.
func TestRunCalibrateTapeOnly(t *testing.T) {
	requireTmux(t)
	manifest, workdir := liveManifest(t)
	err := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, readyMilk),
		srcConfig:       writeSrcConfig(t),
		tapeOnly:        true,
		marginOverride:  1.5,
		timeoutOverride: 3 * time.Second,
		session:         "showcase-tape",
	})
	if err != nil {
		t.Fatalf("tape-only run: %v", err)
	}
	// The tape lands beside the manifest with calibrated sleeps.
	tape := filepath.Join(filepath.Dir(manifest), "demo.tape")
	data, err := os.ReadFile(tape)
	if err != nil {
		t.Fatalf("read tape: %v", err)
	}
	if len(data) == 0 || !strings.Contains(string(data), "Type@0ms") {
		t.Errorf("tape missing launch line:\n%s", data)
	}
	// The seed master persists; the active root was cleared for re-copy.
	if fi, err := os.Stat(workdir + "-seed"); err != nil || !fi.IsDir() {
		t.Errorf("seed root missing: %v", err)
	}
	if _, err := os.Stat(workdir + "-root"); !os.IsNotExist(err) {
		t.Errorf("active root should be cleared, stat err = %v", err)
	}
}

// Calibration failing at the readiness wait returns the error annotated
// with the session hint (the runner-B twin of TestRunVerifyFailure).
func TestRunCalibrateFailure(t *testing.T) {
	requireTmux(t)
	manifest, _ := liveManifest(t)
	err := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, silentMilk),
		srcConfig:       writeSrcConfig(t),
		tapeOnly:        true,
		timeoutOverride: time.Second,
		session:         "showcase-cfail",
	})
	if err == nil {
		t.Fatal("calibrate with silent subject: want error, got nil")
	}
	if !strings.Contains(err.Error(), "did not become ready") {
		t.Errorf("err = %v, want readiness-timeout error", err)
	}
	if !strings.Contains(err.Error(), "-keep to inspect") {
		t.Errorf("err = %v, want session-hint line", err)
	}
}

// ---- main() ----------------------------------------------------------------

// main()'s success path: flag parsing into run() and a clean return.
// main() redefines the flag set on every call, so this is deliberately the
// only main() invocation in the package's tests — the derive entry point is
// the one path that exits without os.Exit. Guarded so a re-run of the
// binary within one process (-count=N) skips instead of panicking.
func TestMainDeriveSuccess(t *testing.T) {
	if mainRan {
		t.Skip("main() may only run once per process (flag redefinition)")
	}
	mainRan = true
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "main-derive-1"
	body := `{"id":"` + id + `","cwd":"` + root + `","last_used":"` + nowRFC3339() +
		`","history":[{"role":"user","agent":"primary","content":"hello from main"}]}`
	if err := os.WriteFile(filepath.Join(sessions, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "derived.yaml")

	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()
	os.Args = []string{"showcase", "-derive", id, "-derive-out", out}
	main()

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("main() did not write derive output: %v", err)
	}
	if !strings.Contains(string(data), "hello from main") {
		t.Errorf("derived manifest missing the typed turn:\n%s", data)
	}
}

// ---- more run() branches ---------------------------------------------------

// The full record pass: a fake vhs "records" an .mp4 output, so the run
// stops at the mp4-is-the-recording success path (no gif derive).
func TestRunRecordMP4Output(t *testing.T) {
	requireTmux(t)
	dir := t.TempDir()
	plot := filepath.Join(dir, "plot")
	if err := os.MkdirAll(plot, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.mp4")
	// The fake vhs writes the artifact the mp4-output path stats for.
	vhs := filepath.Join(dir, "vhs")
	script := "#!/bin/sh\nprintf x > '" + out + "'\nexit 0\n"
	if err := os.WriteFile(vhs, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The preflight resolves vhs from PATH (vhsBin only names the binary to
	// execute), so expose the fake there too — CI images have no real vhs.
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	manifest := filepath.Join(dir, "showcase.yaml")
	yaml := `name: record
output: ` + out + `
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
	err := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, readyMilk),
		vhsBin:          vhs,
		srcConfig:       writeSrcConfig(t),
		timeoutOverride: 3 * time.Second,
		session:         "showcase-record",
	})
	if err != nil {
		t.Fatalf("record run: %v", err)
	}
	if fi, err := os.Stat(out); err != nil || fi.Size() == 0 {
		t.Errorf("fake recording missing: %v", err)
	}
}

// -keep: the cal root and the tmux session survive; stderr names them.
// The beat's skip_if matches the pane, so the timings table prints the
// "skipped" state too.
func TestRunCalibrateKeepAndSkipped(t *testing.T) {
	requireTmux(t)
	dir := t.TempDir()
	plot := filepath.Join(dir, "plot")
	if err := os.MkdirAll(plot, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "showcase.yaml")
	yaml := `name: keep
output: out.gif
launch: "--new"
margin: 1.5
workdir: ` + plot + `
terminal:
  cols: 80
  rows: 24
beats:
  - id: b1
    skip_if: "role:"
    steps:
      - key: Enter
`
	if err := os.WriteFile(manifest, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	// Capture stderr: the keep line and the skipped timing land there.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	runErr := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, readyMilk),
		srcConfig:       writeSrcConfig(t),
		tapeOnly:        true,
		keep:            true,
		timeoutOverride: 3 * time.Second,
		session:         "showcase-keep",
	})
	os.Stderr = old
	w.Close()
	buf := make([]byte, 1<<16)
	n, _ := r.Read(buf)
	r.Close()
	if runErr != nil {
		t.Fatalf("keep run: %v", runErr)
	}
	stderr := string(buf[:n])
	if !strings.Contains(stderr, "kept cal root") {
		t.Errorf("stderr missing keep line:\n%s", stderr)
	}
	if !strings.Contains(stderr, "skipped") {
		t.Errorf("stderr missing skipped timing:\n%s", stderr)
	}
	// -keep leaves both behind — tidy them up here.
	if out, err := exec.Command("tmux", "kill-session", "-t", "showcase-keep").CombinedOutput(); err != nil {
		t.Errorf("kill kept session: %v (%s)", err, out)
	}
	for _, line := range strings.Split(stderr, "\n") {
		if i := strings.Index(line, "kept cal root "); i >= 0 {
			rest := line[i+len("kept cal root "):]
			if j := strings.IndexByte(rest, ' '); j >= 0 {
				rest = rest[:j]
			}
			if err := os.RemoveAll(rest); err != nil {
				t.Errorf("remove kept cal root: %v", err)
			}
		}
	}
}

// -derive without -derive-out writes the manifest to stdout.
func TestRunDeriveToStdout(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "derive-stdout-1"
	body := `{"id":"` + id + `","cwd":"` + root + `","last_used":"` + nowRFC3339() +
		`","history":[{"role":"user","agent":"primary","content":"typed turn"}]}`
	if err := os.WriteFile(filepath.Join(sessions, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runErr := run(runOpts{derive: id})
	os.Stdout = old
	w.Close()
	buf := make([]byte, 1<<16)
	n, _ := r.Read(buf)
	r.Close()
	if runErr != nil {
		t.Fatalf("derive to stdout: %v", runErr)
	}
	if !strings.Contains(string(buf[:n]), "replay_session") {
		t.Errorf("stdout missing derived manifest:\n%s", buf[:n])
	}
}

// A relative (non-".") workdir resolves against the invocation directory.
func TestRunVerifyRelativeWorkdir(t *testing.T) {
	requireTmux(t)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "showcase.yaml")
	yaml := `name: relwd
output: out.gif
launch: "--new"
margin: 1.5
workdir: ..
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
	err := run(runOpts{
		manifestPath:    manifest,
		milkBin:         writeFakeMilk(t, readyMilk),
		srcConfig:       writeSrcConfig(t),
		verify:          true,
		timeoutOverride: 3 * time.Second,
		session:         "showcase-relwd",
	})
	if err != nil {
		t.Fatalf("relative-workdir verify: %v", err)
	}
}

// Fast failure paths after the preflight: unwritable temp root (MkdirTemp),
// unparseable source config (WriteCleanConfig), failing seed (RunSeeds).
func TestRunPostPreflightErrors(t *testing.T) {
	requireTmux(t)
	fake := writeFakeMilk(t, readyMilk)

	t.Run("temp root not creatable", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", blocker)
		err := run(runOpts{
			manifestPath: minimalManifest(t),
			milkBin:      fake,
			srcConfig:    writeSrcConfig(t),
			verify:       true,
		})
		if err == nil {
			t.Fatal("MkdirTemp under a file: want error, got nil")
		}
	})

	t.Run("source config unparseable", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := run(runOpts{
			manifestPath: minimalManifest(t),
			milkBin:      fake,
			srcConfig:    bad,
			verify:       true,
		})
		if err == nil || !strings.Contains(err.Error(), "parsing config") {
			t.Fatalf("err = %v, want config-parse error", err)
		}
	})

	t.Run("failing seed", func(t *testing.T) {
		dir := t.TempDir()
		plot := filepath.Join(dir, "plot")
		if err := os.MkdirAll(plot, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := filepath.Join(dir, "showcase.yaml")
		// Passes on the cal root, fails on the record root (marker already
		// left behind by the first pass) — MaterializeSeed's RunSeeds never
		// runs because we fail at the cal pass itself... the cal pass is
		// the first RunSeeds, so make the seed fail unconditionally there.
		yaml := `name: seedfail
output: out.gif
launch: "--new"
margin: 1.5
workdir: ` + plot + `
seed:
  - "exit 3"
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
		err := run(runOpts{
			manifestPath: manifest,
			milkBin:      fake,
			srcConfig:    writeSrcConfig(t),
			verify:       true,
		})
		if err == nil || !strings.Contains(err.Error(), "seed 0") {
			t.Fatalf("err = %v, want seed failure", err)
		}
	})
}
