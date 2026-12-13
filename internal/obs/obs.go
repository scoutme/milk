package obs

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/scoutme/milk/internal/config"
)

const instrumentationScope = "github.com/scoutme/milk"

// CheckFileSizes checks all otel signal files and debug log files against
// warn_mb and max_mb thresholds. Returns a warning message if any file exceeds
// warn_mb, and whether any file exceeded max_mb (in which case OTel should be disabled).
func CheckFileSizes(cfg config.OtelConfig, otelDir string) (warning string, exceeded bool) {
	if !cfg.Enabled {
		return "", false
	}
	stats := FileStats(otelDir)
	// Add debug log file stats (they live in ~/.milk/, not ~/.milk/otel/).
	for _, dbgPath := range debugLogPathsFn() {
		stats = append(stats, statFileFromPath(dbgPath))
	}
	for _, s := range stats {
		mb := float64(s.Bytes) / 1024.0 / 1024.0
		if cfg.MaxMB > 0 && mb >= float64(cfg.MaxMB) {
			return fmt.Sprintf("otel file %s is %.1f MB (max_mb=%d) — OTel disabled for this session; run /otel trim to reset",
				s.Name, mb, cfg.MaxMB), true
		}
		if cfg.WarnMB > 0 && mb >= float64(cfg.WarnMB) {
			warning = fmt.Sprintf("%s is %.1f MB — run /otel trim to archive", s.Path, mb)
		}
	}
	return warning, false
}

// debugLogPathsFn is a package-level function variable returning the paths of
// the three debug log files. It is overridable in tests to isolate them from
// the real user home directory (which would cause destructive side effects on
// real debug logs during Trim/CheckFileSizes).
var debugLogPathsFn = defaultDebugLogPaths

func defaultDebugLogPaths() []string {
	var paths []string
	if p, err := config.CLIDebugLogPath(); err == nil {
		paths = append(paths, p)
	}
	if p, err := config.LocalDebugLogPath(); err == nil {
		paths = append(paths, p)
	}
	if p, err := config.SubprocessDebugLogPath(); err == nil {
		paths = append(paths, p)
	}
	return paths
}

// StartSpan is a convenience wrapper for starting a named span. When the
// context carries a session id (ContextWithSessionID — set at the TUI/ACP
// turn entry points) the span is stamped with it, so records in the shared
// traces file stay attributable per session (#455).
func StartSpan(ctx context.Context, spanName string, attrs ...attribute.KeyValue) (context.Context, oteltrace.Span) {
	if sid := SessionIDFromContext(ctx); sid != "" {
		attrs = append(attrs, attribute.String("session_id", sid))
	}
	return Tracer(instrumentationScope).Start(ctx, spanName,
		oteltrace.WithAttributes(attrs...),
	)
}

// EndSpan ends a span, recording an error if non-nil.
func EndSpan(span oteltrace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// RecordDuration records a duration histogram value with the given meter, instrument name, and labels.
func RecordDuration(ctx context.Context, meterName, instrument string, elapsed time.Duration, attrs ...attribute.KeyValue) {
	m := Meter(meterName)
	h, err := m.Float64Histogram(instrument, withUnit("ms"))
	if err != nil {
		Warn("obs: histogram init failed", "instrument", instrument, "err", err)
		return
	}
	h.Record(ctx, float64(elapsed.Milliseconds()), withAttrs(attrs...))
}

// Inc increments a named counter by 1.
func Inc(ctx context.Context, meterName, instrument string, attrs ...attribute.KeyValue) {
	Add(ctx, meterName, instrument, 1, attrs...)
}

// Add increments a named counter by n. No-op when n <= 0.
func Add(ctx context.Context, meterName, instrument string, n int64, attrs ...attribute.KeyValue) {
	if n <= 0 {
		return
	}
	m := Meter(meterName)
	c, err := m.Int64Counter(instrument)
	if err != nil {
		Warn("obs: counter init failed", "instrument", instrument, "err", err)
		return
	}
	c.Add(ctx, n, withAttrs(attrs...))
}

// AddFloat increments a named float64 counter by v. No-op when v <= 0.
func AddFloat(ctx context.Context, meterName, instrument string, v float64, attrs ...attribute.KeyValue) {
	if v <= 0 {
		return
	}
	m := Meter(meterName)
	c, err := m.Float64Counter(instrument)
	if err != nil {
		Warn("obs: counter init failed", "instrument", instrument, "err", err)
		return
	}
	c.Add(ctx, v, withAttrs(attrs...))
}

// RecordTokens emits prompt, completion, and total token counters with model
// and agent-role labels, and updates the in-memory session accumulator.
// model and agentRole must be non-empty.
// agentRole should be "primary", "escalation", "escalation:subagent",
// "escalation:workflow", or "router".
// Additional attrs are merged into the metric labels (e.g. "kind" for
// subagent/workflow classification).
func RecordTokens(ctx context.Context, model, agentRole string, prompt, completion int64, extraAttrs ...attribute.KeyValue) {
	if model == "" || agentRole == "" || (prompt == 0 && completion == 0) {
		return
	}
	attrs := []attribute.KeyValue{
		attribute.String("model", model),
		attribute.String("agent", agentRole),
	}
	// Stamp the turn's session id as a data-point label (#459 option C): the
	// cumulative /usage table subtracts this session's flushed datapoints
	// before adding the session store's totals, which is only computable when
	// the counters say which session they belong to. Mirrors StartSpan's #455
	// stamping; omitted when the ctx carries no session (ContextWithSessionID
	// is set at the TUI/ACP turn entry points). Card bounded by the sessions
	// run in one config root (pruned with the metrics file on trim).
	sid := SessionIDFromContext(ctx)
	if sid != "" {
		attrs = append(attrs, attribute.String("session_id", sid))
	}
	attrs = append(attrs, extraAttrs...)
	Add(ctx, instrumentationScope, "milk.tokens.prompt", prompt, attrs...)
	Add(ctx, instrumentationScope, "milk.tokens.completion", completion, attrs...)
	Add(ctx, instrumentationScope, "milk.tokens.total", prompt+completion, attrs...)
	accumulateSessionTokens(model, agentRole, prompt, completion)
	dbgKV := []any{"model", model, "agent", agentRole, "prompt", prompt, "completion", completion}
	if sid != "" {
		dbgKV = append(dbgKV, "session_id", sid) // same attribution as the metric label
	}
	Debug("tokens", dbgKV...)
}

// RecordScore records a single float64 histogram value for milk.router.score.
// Called once per soft-scoring pass (i.e. when no hard rule fires).
func RecordScore(ctx context.Context, score float64) {
	m := Meter(instrumentationScope)
	h, err := m.Float64Histogram("milk.router.score")
	if err != nil {
		Warn("obs: histogram init failed", "instrument", "milk.router.score", "err", err)
		return
	}
	h.Record(ctx, score)
}

// SetGauge records the current value of a gauge: the last recorded value is
// exported on every collection from then until shutdown. Deliberately a
// *synchronous* gauge — the previous implementation registered a fresh
// observable callback per call, which stacked one registration per call
// (unbounded over a session's consolidation passes), exported the value
// captured at registration rather than the current one, and — because the
// OTel global delegate re-applies held observable callbacks when a real
// provider is set later — could emit *other sessions' values* for the same
// series (observed as milk.memory.global_size = 1 while every Record said 0,
// issue #378).
func SetGauge(ctx context.Context, meterName, instrument string, value int64, attrs ...attribute.KeyValue) {
	m := Meter(meterName)
	g, err := m.Int64Gauge(instrument)
	if err != nil {
		Warn("obs: gauge init failed", "instrument", instrument, "err", err)
		return
	}
	g.Record(ctx, value, otelmetric.WithAttributes(attrs...))
}
