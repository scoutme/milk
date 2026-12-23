package main

// Coverage for the config-CLI helpers, otel debug toggle and session list/drop
// in main.go (top-up wave). All state is isolated: config root → t.TempDir(),
// cwd → t.TempDir(), package flags saved/restored, stdin swapped via pipe.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/obs"
)

// topupIsolate puts config root, cwd and the CLI scope flags into a known
// state and restores everything afterwards.
func topupIsolate(t *testing.T) string {
	t.Helper()
	prevRoot := config.SetRoot(t.TempDir())
	cwd := t.TempDir()
	t.Chdir(cwd)
	oldLocal, oldGlobal, oldSession := flagLocal, flagGlobal, flagSession
	flagLocal, flagGlobal, flagSession = false, false, ""
	t.Cleanup(func() {
		config.SetRoot(prevRoot)
		flagLocal, flagGlobal, flagSession = oldLocal, oldGlobal, oldSession
	})
	return cwd
}

func TestTopupLogFormatToggle(t *testing.T) {
	// save: plain "" → snapshot "text", switch to pretty.
	o := &config.OtelConfig{}
	savePrettyLogFormat(o)
	if o.LogFormat != obs.LogFormatPretty || o.PreDebugLogFormat != "text" {
		t.Fatalf("plain save: %+v", o)
	}
	restoreLogFormat(o)
	if o.LogFormat != "text" || o.PreDebugLogFormat != "" {
		t.Fatalf("plain restore: %+v", o)
	}

	// save: explicit "json" → snapshot json.
	o = &config.OtelConfig{LogFormat: "json"}
	savePrettyLogFormat(o)
	if o.LogFormat != obs.LogFormatPretty || o.PreDebugLogFormat != "json" {
		t.Fatalf("json save: %+v", o)
	}

	// save: pretty already on → untouched (no snapshot).
	o = &config.OtelConfig{LogFormat: obs.LogFormatPretty}
	savePrettyLogFormat(o)
	if o.PreDebugLogFormat != "" {
		t.Fatalf("pretty save must not snapshot: %+v", o)
	}

	// save: "off" stays off.
	o = &config.OtelConfig{LogFormat: "off"}
	savePrettyLogFormat(o)
	if o.LogFormat != "off" || o.PreDebugLogFormat != "" {
		t.Fatalf("off save: %+v", o)
	}

	// restore with no snapshot → no-op.
	o = &config.OtelConfig{LogFormat: "json"}
	restoreLogFormat(o)
	if o.LogFormat != "json" {
		t.Fatalf("restore without snapshot: %+v", o)
	}
}

func TestTopupRunOtelDebug(t *testing.T) {
	cwd := topupIsolate(t)
	_ = cwd
	flagLocal = true // avoid the scope prompt; save into the local config

	// enable → DEBUG level, pretty format, debug logs on, persisted.
	if err := runOtelDebug(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// the toggle saves to the local scope (flagLocal) — check the file it
	// wrote, then the merged view LoadWithLocal produces.
	raw, err := os.ReadFile(filepath.Join(cwd, ".milk", "config.json"))
	if err != nil {
		t.Fatalf("local config after enable: %v", err)
	}
	var onCfg config.Config
	if err := json.Unmarshal(raw, &onCfg); err != nil {
		t.Fatalf("local config JSON: %v", err)
	}
	if onCfg.Otel.LogLevel != "DEBUG" || !onCfg.Otel.LogContext {
		t.Fatalf("enabled local cfg: %+v", onCfg.Otel)
	}
	if !onCfg.DebugCLILog || !onCfg.DebugLocalLog || !onCfg.DebugSubprocessLog {
		t.Fatalf("debug flags not enabled: %+v", onCfg)
	}
	if onCfg.Otel.PreDebugLogLevel == "DEBUG" {
		t.Fatal("must not snapshot DEBUG as the previous level")
	}
	_, _, merged, hasLocal, err := config.LoadWithLocal()
	if err != nil {
		t.Fatal(err)
	}
	if !hasLocal || merged.Otel.LogLevel != "DEBUG" {
		t.Fatalf("merged view: hasLocal=%v level=%q", hasLocal, merged.Otel.LogLevel)
	}

	// enable again → level already DEBUG, snapshot branch skipped.
	if err := runOtelDebug(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}

	// disable → previous level restored, debug flags off.
	if err := runOtelDebug(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(cwd, ".milk", "config.json"))
	if err != nil {
		t.Fatalf("local config after disable: %v", err)
	}
	var offCfg config.Config
	if err := json.Unmarshal(raw, &offCfg); err != nil {
		t.Fatalf("local config JSON: %v", err)
	}
	if offCfg.Otel.LogLevel == "DEBUG" {
		t.Fatalf("disable must leave DEBUG: %q", offCfg.Otel.LogLevel)
	}
	if offCfg.Otel.PreDebugLogLevel != "" {
		t.Fatalf("disable must clear the snapshot: %q", offCfg.Otel.PreDebugLogLevel)
	}
	if offCfg.DebugCLILog || offCfg.DebugLocalLog || offCfg.DebugSubprocessLog {
		t.Fatal("debug flags not disabled")
	}
}

func TestTopupResolveSaveScope(t *testing.T) {
	topupIsolate(t)

	flagLocal = true
	if got := resolveSaveScope(); got != "local" {
		t.Fatalf("--local → %q", got)
	}
	flagLocal, flagGlobal = false, true
	if got := resolveSaveScope(); got != "global" {
		t.Fatalf("--global → %q", got)
	}
	// no flag, no local config → global (no prompt).
	flagGlobal = false
	if got := resolveSaveScope(); got != "global" {
		t.Fatalf("no local config → %q", got)
	}
	// promptScopeIfNeeded is an alias — same answer.
	if got := promptScopeIfNeeded(); got != "global" {
		t.Fatalf("promptScopeIfNeeded → %q", got)
	}

	// local config present → prompt. Feed stdin.
	if err := ensureLocalConfig(""); err != nil {
		t.Fatal(err)
	}
	feedStdin := func(s string) {
		f, err := os.CreateTemp(t.TempDir(), "stdin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		old := os.Stdin
		os.Stdin = f
		t.Cleanup(func() { os.Stdin = old; f.Close() })
	}
	feedStdin("n\n")
	if got := resolveSaveScope(); got != "global" {
		t.Fatalf("prompt n → %q", got)
	}
	feedStdin("y\n")
	if got := resolveSaveScope(); got != "local" {
		t.Fatalf("prompt y → %q", got)
	}
	feedStdin("")
	if got := resolveSaveScope(); got != "local" {
		t.Fatalf("prompt EOF → %q", got)
	}
	feedStdin("nope\n")
	if got := resolveSaveScope(); got != "local" {
		t.Fatalf("prompt junk → %q", got)
	}
}

func TestTopupEnsureLocalConfig(t *testing.T) {
	cwd := topupIsolate(t)

	if err := ensureLocalConfig(""); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(cwd, ".milk", "config.json")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("local config not created: %v", err)
	}
	// second call → already exists, no error.
	if err := ensureLocalConfig(""); err != nil {
		t.Fatalf("existing: %v", err)
	}
	// explicit dir.
	other := t.TempDir()
	if err := ensureLocalConfig(other); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, ".milk", "config.json")); err != nil {
		t.Fatalf("explicit dir not created: %v", err)
	}
}

func TestTopupSaveConfigForScope(t *testing.T) {
	topupIsolate(t)

	cfg := config.Config{Agent: "named"}
	// global scope → writes the config root's global config.
	if err := saveConfigForScope(cfg, "global"); err != nil {
		t.Fatalf("global save: %v", err)
	}
	// local scope → creates .milk/config.json first, then saves there.
	if err := saveConfigForScope(cfg, "local"); err != nil {
		t.Fatalf("local save: %v", err)
	}
	got, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "named" {
		t.Fatalf("round trip: %+v", got)
	}

	// forced variant (init path) — same scopes, bypasses the persist guard.
	if err := saveConfigForScopeForced(cfg, "global"); err != nil {
		t.Fatalf("forced global: %v", err)
	}
	if err := saveConfigForScopeForced(cfg, "local"); err != nil {
		t.Fatalf("forced local: %v", err)
	}
}

func TestTopupRunConfigInitEmptyCLI(t *testing.T) {
	cwd := topupIsolate(t)

	// default scope is local.
	if err := runConfigInitEmptyCLI(); err != nil {
		t.Fatalf("local init: %v", err)
	}
	p := filepath.Join(cwd, ".milk", "config.json")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("local file: %v", err)
	}
	if !json.Valid(data) {
		t.Fatalf("invalid JSON: %q", data)
	}
	// second run → already-exists error path.
	if err := runConfigInitEmptyCLI(); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected exists error, got %v", err)
	}

	// --global targets the global config instead.
	cwd2 := topupIsolate(t)
	_ = cwd2
	flagGlobal, flagLocal = true, false
	if err := runConfigInitEmptyCLI(); err != nil {
		t.Fatalf("global init: %v", err)
	}
}

func TestTopupRunConfigPrintAndShow(t *testing.T) {
	topupIsolate(t)

	// no local config → global-only paths.
	if err := runConfigPrint(); err != nil {
		t.Fatalf("print without local: %v", err)
	}
	if err := runConfigShow(); err != nil {
		t.Fatalf("show without local: %v", err)
	}

	// with local config → merged paths.
	if err := ensureLocalConfig(""); err != nil {
		t.Fatal(err)
	}
	if err := runConfigPrint(); err != nil {
		t.Fatalf("print with local: %v", err)
	}
	if err := runConfigShow(); err != nil {
		t.Fatalf("show with local: %v", err)
	}
}

func TestTopupRunListAndDrop(t *testing.T) {
	cwd := topupIsolate(t)

	// an empty store has nothing to drop — seed a session first.
	if res := opSessionNew(cwd, ""); res.err != nil {
		t.Fatalf("seed session: %v", res.err)
	}
	// drop the seeded session (lands on a fresh one and says so).
	if err := runDrop(); err != nil {
		t.Fatalf("drop: %v", err)
	}
	// list: a session now exists.
	if err := runList(false); err != nil {
		t.Fatalf("list: %v", err)
	}
	// all flag takes the other branch.
	if err := runList(true); err != nil {
		t.Fatalf("list --all: %v", err)
	}
	// explicit bogus ref → cliSessionErr path.
	flagSession = "no-such-session-ref"
	if err := runDrop(); err == nil {
		t.Fatal("expected error for unknown session ref")
	}
	flagSession = ""
}
