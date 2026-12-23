package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/testutil"
)

// --- metric helpers --------------------------------------------------------

func TestIncAddAddFloatRecordScoreSetGauge(t *testing.T) {
	ctx := context.Background()
	// Global (no-op) meter providers are enough: these only need to not error.
	Inc(ctx, "m", "milk.test.counter", attribute.String("k", "v"))
	Add(ctx, "m", "milk.test.counter", 0)      // no-op branch
	Add(ctx, "m", "milk.test.counter", -5)     // no-op branch
	AddFloat(ctx, "m", "milk.test.float", 0)   // no-op branch
	AddFloat(ctx, "m", "milk.test.float", 1.5) // record branch
	RecordScore(ctx, 0.42)                     // milk.router.score histogram
	RecordDuration(ctx, "m", "milk.test.hist", time.Millisecond)
	SetGauge(ctx, "m", "milk.test.gauge", 7, attribute.Int("n", 1))
}

func TestEndSpan_RecordsErrorAndEnds(t *testing.T) {
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tr := tp.Tracer("test")
	ctx, span := tr.Start(context.Background(), "span-with-error")
	_ = ctx
	EndSpan(span, context.Canceled)
	_, okSpan := tr.Start(context.Background(), "span-ok")
	EndSpan(okSpan, nil)
}

// --- lifecycle events ------------------------------------------------------

func TestEventAndEventWarn_EmitWithAllValueTypes(t *testing.T) {
	prev := milkLogger.Load()
	milkLogger.Store(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { milkLogger.Store(prev) })

	var typedNil error
	Event("background.spawned",
		"job", "j-1",
		"count", 3,
		"big", int64(1<<40),
		"ok", true,
		"ratio", 0.5,
		"elapsed", 25*time.Millisecond,
		"err", context.Canceled,
		"nilerr", typedNil,
		"odd-key-not-string", 1, // non-string key + odd trailing value dropped
	)
	EventWarn("background.failed", "reason", "boom")
	Event("no-logger-after-restore")
}

// --- OTel helpers ----------------------------------------------------------

func TestInitializedGate(t *testing.T) {
	if Initialized() {
		t.Skip("another test already ran Init; gate state is Init-owned")
	}
	if !Enabled() {
		t.Fatal("emission gate must start open (zero value = enabled)")
	}
	// Disabled Init: no exporters, gate closed, Initialized stays false.
	shutdown, err := Init(config.OtelConfig{Enabled: false}, t.TempDir())
	if err != nil {
		t.Fatalf("Init(disabled): %v", err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown(disabled): %v", err)
	}
	if Initialized() {
		t.Error("disabled Init must not report Initialized")
	}
	if Enabled() {
		t.Error("disabled Init must close the emission gate")
	}
	t.Cleanup(func() {
		off.Store(false)
		sizeTrip.Store(false)
		initd.Store(false)
		runtimeState.dir = ""
		runtimeState.cfg = config.OtelConfig{}
	})
}

func TestInit_EnabledBuildsSignalFilesAndShutsDown(t *testing.T) {
	testutil.SandboxHome(t) // milk.log resolves through config.Dir() → HOME

	prevTracer := otel.GetTracerProvider()
	prevMeter := otel.GetMeterProvider()
	otelDir := t.TempDir()
	prevRuntime := runtimeState
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTracer)
		otel.SetMeterProvider(prevMeter)
		runtimeState = prevRuntime
		off.Store(false)
		sizeTrip.Store(false)
		initd.Store(false)
	})

	cfg := config.OtelConfig{
		Enabled:  true,
		Traces:   true,
		Metrics:  true,
		LogLevel: "debug",
	}
	shutdown, err := Init(cfg, otelDir)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if !Initialized() {
		t.Fatal("enabled Init must report Initialized")
	}
	if !Enabled() {
		t.Fatal("enabled Init must open the emission gate")
	}
	if runtimeState.dir != otelDir {
		t.Errorf("runtimeState.dir = %q, want %q", runtimeState.dir, otelDir)
	}
	for _, name := range []string{"traces.jsonl", "metrics.jsonl", "logs.jsonl"} {
		if _, err := os.Stat(filepath.Join(otelDir, name)); err != nil {
			t.Errorf("signal file %s missing: %v", name, err)
		}
	}
	// flush interval: default (0) → 24h, configured → minutes.
	if got := metricFlushInterval(cfg); got != 24*time.Hour {
		t.Errorf("default flush interval = %v, want 24h", got)
	}
	if got := metricFlushInterval(config.OtelConfig{MetricsFlushMinutes: 5}); got != 5*time.Minute {
		t.Errorf("flush interval 5 = %v, want 5m", got)
	}

	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if Initialized() {
		t.Error("shutdown must clear Initialized")
	}
}

func TestOpenSignalFile(t *testing.T) {
	dir := t.TempDir()
	f, err := openSignalFile(dir, "traces.jsonl")
	if err != nil {
		t.Fatalf("openSignalFile: %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString("line\n"); err != nil {
		t.Fatal(err)
	}
	// Second open must append, not truncate.
	f2, err := openSignalFile(dir, "traces.jsonl")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	f2.Close()
	data, err := os.ReadFile(filepath.Join(dir, "traces.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "line\n" {
		t.Errorf("file = %q, want append semantics", data)
	}
}

// --- obs tools -------------------------------------------------------------

func TestToolSchemasAndDispatchers(t *testing.T) {
	schemas := ToolSchemas()
	if len(schemas) != 2 {
		t.Fatalf("ToolSchemas() = %d entries, want 2", len(schemas))
	}
	names := make([]string, 0, len(schemas))
	for _, s := range schemas {
		fn, _ := s["function"].(map[string]any)
		name, _ := fn["name"].(string)
		names = append(names, name)
	}
	if strings.Join(names, ",") != "get_metrics,search_signals" {
		t.Errorf("tool names = %v, want get_metrics,search_signals", names)
	}

	dir := t.TempDir()
	// get_metrics over an empty dir → friendly hint.
	out := DispatchGetMetrics(dir)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("DispatchGetMetrics must return JSON: %v", err)
	}
	if _, ok := parsed["output"].(string); !ok {
		t.Errorf("DispatchGetMetrics output = %#v, want string", parsed["output"])
	}

	// search_signals: invalid args, missing pattern, and a real hit.
	if err := os.WriteFile(filepath.Join(dir, "logs.jsonl"), []byte(`{"body":"needle found here"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := DispatchSearchSignals(dir, "{not json")
	if !strings.Contains(bad, "invalid arguments") {
		t.Errorf("invalid args response = %s", bad)
	}
	empty := DispatchSearchSignals(dir, `{"pattern":"  "}`)
	if !strings.Contains(empty, "pattern is required") {
		t.Errorf("empty pattern response = %s", empty)
	}
	hit := DispatchSearchSignals(dir, `{"pattern":"needle","max_results":5}`)
	if !strings.Contains(hit, "needle") {
		t.Errorf("hit response must mention the match: %s", hit)
	}
}

// --- session token accessors ----------------------------------------------

func TestSessionTokenPrefixAccessors(t *testing.T) {
	ResetSessionTokens()
	t.Cleanup(ResetSessionTokens)

	ctx := context.Background()
	RecordTokens(ctx, "model-x", "primary", 10, 5)
	RecordTokens(ctx, "model-x", "escalation", 3, 2)
	RecordTokens(ctx, "model-x", "escalation:subagent", 7, 1)
	AccumulateCacheTokens("model-x", "escalation", 100, 20)
	AccumulateCacheTokens("model-x", "escalation:subagent", 50, 10)
	RecordTiming(ctx, "model-x", "escalation:subagent", time.Second, 2*time.Second)
	IncrementTurnCount()
	IncrementTurnCount()

	if got := SessionPromptTotal(); got != 20 {
		t.Errorf("SessionPromptTotal = %d, want 20", got)
	}
	if got := SessionCompletionTotal(); got != 8 {
		t.Errorf("SessionCompletionTotal = %d, want 8", got)
	}
	if p, c := SessionTokensByRolePrefix("escalation"); p != 10 || c != 3 {
		t.Errorf("SessionTokensByRolePrefix(escalation) = %d/%d, want 10/3", p, c)
	}
	if p, c := SessionTokensByRolePrefix("nope"); p != 0 || c != 0 {
		t.Errorf("SessionTokensByRolePrefix(nope) = %d/%d, want 0/0", p, c)
	}
	if r, w := SessionCacheByRolePrefix("escalation"); r != 150 || w != 30 {
		t.Errorf("SessionCacheByRolePrefix(escalation) = %d/%d, want 150/30", r, w)
	}
	ttft, decode, reqs := SessionTimingByRolePrefix("escalation")
	if reqs != 1 || ttft != 1 || decode != 2 {
		t.Errorf("SessionTimingByRolePrefix(escalation) = %v/%v/%d, want 1/2/1", ttft, decode, reqs)
	}
	if _, _, reqs := SessionTimingByRolePrefix("nope"); reqs != 0 {
		t.Errorf("SessionTimingByRolePrefix(nope) reqs = %d, want 0", reqs)
	}
	_, turns := SessionTotals()
	if turns != 2 {
		t.Errorf("turn count = %d, want 2", turns)
	}
}

// --- debug logging ---------------------------------------------------------

func TestParseLogLevelTable(t *testing.T) {
	cases := map[string]slog.Level{
		"DEBUG":   slog.LevelDebug,
		"debug":   slog.LevelDebug,
		" WARN":   slog.LevelWarn,
		"warning": slog.LevelWarn,
		"ERROR":   slog.LevelError,
		"":        slog.LevelInfo,
		"bogus":   slog.LevelInfo,
	}
	for in, want := range cases {
		if got := parseLogLevel(in); got != want {
			t.Errorf("parseLogLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestDebugCtxWarnAndLogPayload(t *testing.T) {
	prev := milkLogger.Load()
	var buf bytes.Buffer
	milkLogger.Store(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { milkLogger.Store(prev) })

	ctx := ContextWithSessionID(context.Background(), "sess-1")
	DebugCtx(ctx, "debug with ctx", "k", "v")
	Debug("plain debug")
	Warn("careful", "n", 1)
	LogPayload("http://localhost/v1/chat", []byte(`{"x":1}`), "job", "j-1")
	LogPayload("http://localhost/v1/chat", nil) // empty payload → no-op
	if buf.Len() == 0 {
		t.Error("logger must receive the emitted lines")
	}

	// Disabled logger: every helper must be a no-op.
	milkLogger.Store(nil)
	DebugCtx(ctx, "dropped")
	Warn("dropped")
	LogPayload("ep", []byte("{}"))
	if l := Logger(); l == nil {
		t.Error("Logger() must return a usable (discard) logger when unset")
	}
}

func TestPidHandlerWithAttrsAndGroup(t *testing.T) {
	h := newLogHandler("text", io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo})
	ah := h.WithAttrs([]slog.Attr{slog.String("ctx", "test")})
	if ah == nil {
		t.Fatal("WithAttrs must return a handler")
	}
	gh := ah.WithGroup("grp")
	if gh == nil {
		t.Fatal("WithGroup must return a handler")
	}
	// The wrapped handlers must still emit records (pid stamp included).
	var buf bytes.Buffer
	inner := newLogHandler("text", &buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	gh2 := inner.WithAttrs([]slog.Attr{slog.String("a", "b")}).WithGroup("g")
	logger := slog.New(gh2)
	logger.Info("hello", "k", "v")
	if !strings.Contains(buf.String(), "hello") {
		t.Errorf("grouped handler output = %q, want the record", buf.String())
	}
}

// --- file size formatting --------------------------------------------------

func TestFormatBytesAndFormatTS(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{1023, "1023 B"},
		{1536, "1.5 KB"},
		{3 * 1024 * 1024, "3.0 MB"},
	} {
		if got := formatBytes(tc.in); got != tc.want {
			t.Errorf("formatBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := formatTS(""); got != "" {
		t.Errorf("formatTS(\"\") = %q, want empty", got)
	}
	if got := formatTS("2024-05-06T07:08:09Z"); got != "2024-05-06" {
		t.Errorf("formatTS(rfc3339) = %q, want 2024-05-06", got)
	}
	if got := formatTS("1714970000000000000"); got != "2024-05-06" {
		t.Errorf("formatTS(nanos) = %q, want 2024-05-06", got)
	}
	if got := formatTS("not-a-timestamp"); got != "" {
		t.Errorf("formatTS(garbage) = %q, want empty", got)
	}
}
