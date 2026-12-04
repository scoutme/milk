package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	otel "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/log/global"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/obs"
)

// TestPerceptsForAgent_RecordsInjectionMetrics pins the injection telemetry —
// the memory feature's per-turn prompt cost, the one surface that had no
// measurement (recall and consolidation already did). One injected turn lands
// milk.memory.percepts_injected / percept_inject_bytes on the real OTel
// pipeline (temp dir + clean shutdown flush), and a turn that injects nothing
// adds nothing — absent must read as zero-injection, not as noise.
func TestPerceptsForAgent_RecordsInjectionMetrics(t *testing.T) {
	otelDir := t.TempDir()
	shutdown, err := obs.Init(config.OtelConfig{
		Enabled:             true,
		Metrics:             true,
		Traces:              false,
		MetricsFlushMinutes: 1,
	}, otelDir)
	if err != nil {
		t.Fatalf("obs.Init: %v", err)
	}
	shutdownDone := false
	t.Cleanup(func() {
		if !shutdownDone {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			shutdown(ctx) //nolint:errcheck
			cancel()
		}
		// Restore no-op globals so later tests in this package emit into
		// nothing — never into this test's already-closed files.
		global.SetLoggerProvider(sdklog.NewLoggerProvider())
		otel.SetMeterProvider(sdkmetric.NewMeterProvider())
	})

	ctx := context.Background()
	st := memStateWith(t, "55555555-aaaa-bbbb-cccc-000000000006", "the build uses task and go test")
	got := perceptsForAgent(ctx, config.Config{}, st.mem, "how do I run the build", false)
	if len(got) != 1 {
		t.Fatalf("expected one injected percept, got %v", got)
	}
	// A turn with nothing to inject must not move the counters.
	empty := memStateEmpty(t)
	if more := perceptsForAgent(ctx, config.Config{}, empty.mem, "how do I run the build", false); len(more) != 0 {
		t.Fatalf("expected nothing injected from the empty store, got %v", more)
	}

	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	shutdownDone = true
	if err := shutdown(sctx); err != nil {
		cancel()
		t.Fatalf("obs shutdown: %v", err)
	}
	cancel()

	metPath := filepath.Join(otelDir, "metrics.jsonl")
	if v := metricsFinalValue(t, metPath, "milk.memory.percepts_injected"); v != 1 {
		t.Errorf("milk.memory.percepts_injected = %g, want 1", v)
	}
	wantBytes := float64(len(got[0]))
	if v := metricsFinalValue(t, metPath, "milk.memory.percept_inject_bytes"); v != wantBytes {
		t.Errorf("milk.memory.percept_inject_bytes = %g, want %g (injected content bytes)", v, wantBytes)
	}
}

// injectMetricLine is the minimal OTLP-JSON shape metrics.jsonl carries.
type injectMetricLine struct {
	ScopeMetrics []struct {
		Metrics []struct {
			Name string `json:"Name"`
			Data struct {
				DataPoints []struct {
					Value float64 `json:"Value"`
				} `json:"DataPoints"`
			} `json:"Data"`
		} `json:"Metrics"`
	} `json:"ScopeMetrics"`
}

// metricsFinalValue returns the sum of the LAST export line's datapoints for
// one metric name — cumulative counters re-export their totals, so only the
// most recent line reflects the true value (the same semantics as
// internal/memory's parityMetricFinal). Fails the test when the metric never
// appears at all.
func metricsFinalValue(t *testing.T, path, name string) float64 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("metrics file: %v", err)
	}
	defer f.Close()
	sum, seen := -1.0, false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4<<20), 4<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var m injectMetricLine
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		var s float64
		found := false
		for _, sm := range m.ScopeMetrics {
			for _, metric := range sm.Metrics {
				if metric.Name != name {
					continue
				}
				found = true
				for _, dp := range metric.Data.DataPoints {
					s += dp.Value
				}
			}
		}
		if found {
			sum, seen = s, true
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan metrics: %v", err)
	}
	if !seen {
		t.Fatalf("metric %s not present in %s", name, path)
	}
	return sum
}
