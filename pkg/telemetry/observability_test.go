package telemetry

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func counterValue(t *testing.T, c prometheus.Metric) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatalf("read metric: %v", err)
	}
	return m.GetCounter().GetValue()
}

func TestHub_DroppedEventsCounterAndHook(t *testing.T) {
	hub := NewHub()
	defer hub.Close()

	_, unsub := hub.Subscribe()
	defer unsub()

	var hookDrops atomic.Uint64
	removeHook := hub.AddDropHook(func(Event) {
		hookDrops.Add(1)
	})
	defer removeHook()

	// Channel buffer is 64; publishing 100 events without reading drops 36.
	for i := 0; i < 100; i++ {
		hub.Publish(Event{Type: EventToolStarted, SessionID: "s1"})
	}

	if got := hub.DroppedEvents(); got != 36 {
		t.Fatalf("DroppedEvents() = %d, want 36", got)
	}
	if got := hookDrops.Load(); got != 36 {
		t.Fatalf("drop hook calls = %d, want 36", got)
	}
}

func TestMetrics_AttachHubObservesRuntimeTelemetry(t *testing.T) {
	reg := prometheus.NewRegistry()
	metrics := NewMetrics(reg)
	hub := NewHub()
	defer hub.Close()

	// Attach twice to prove idempotency (no double-counting).
	metrics.AttachHub(hub)
	metrics.AttachHub(hub)

	// Slow subscriber to trigger dropped-event metric as well.
	_, unsub := hub.Subscribe()
	defer unsub()

	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Model request -> response with latency, tokens, and cost.
	hub.Publish(Event{
		Type:      EventAgentModelRequest,
		Timestamp: base,
		SessionID: "sess-1",
		Data: map[string]any{
			"turn_id":  "turn-1",
			"step_id":  "step-1",
			"provider": "anthropic",
			"model":    "claude-sonnet-4",
		},
	})
	hub.Publish(Event{
		Type:      EventAgentModelResponse,
		Timestamp: base.Add(250 * time.Millisecond),
		SessionID: "sess-1",
		Data: map[string]any{
			"turn_id":           "turn-1",
			"step_id":           "step-1",
			"provider":          "anthropic",
			"model":             "claude-sonnet-4",
			"prompt_tokens":     120,
			"completion_tokens": 45,
			"cost_usd":          0.0125,
		},
	})

	// Model error.
	hub.Publish(Event{
		Type:      EventAgentModelError,
		Timestamp: base.Add(time.Second),
		SessionID: "sess-1",
		Data: map[string]any{
			"provider":   "anthropic",
			"model":      "claude-sonnet-4",
			"error_code": "rate_limited",
		},
	})

	// Tool start -> success with computed latency.
	hub.Publish(Event{
		Type:      EventToolStarted,
		Timestamp: base,
		SessionID: "sess-1",
		TaskID:    "call-1",
		Data:      map[string]any{"toolName": "read_file"},
	})
	hub.Publish(Event{
		Type:      EventToolCompleted,
		Timestamp: base.Add(40 * time.Millisecond),
		SessionID: "sess-1",
		TaskID:    "call-1",
		Data:      map[string]any{"toolName": "read_file", "success": true},
	})

	// Tool error.
	hub.Publish(Event{
		Type:      EventToolFailed,
		Timestamp: base.Add(50 * time.Millisecond),
		SessionID: "sess-1",
		TaskID:    "call-2",
		Data:      map[string]any{"toolName": "run_shell", "error_code": "exit_nonzero", "duration_ms": 120},
	})

	// Tool denial.
	hub.Publish(Event{
		Type:      EventToolFailed,
		Timestamp: base.Add(60 * time.Millisecond),
		SessionID: "sess-1",
		TaskID:    "call-3",
		Data:      map[string]any{"toolName": "run_shell", "denied": true, "denial_reason": "approval_rejected"},
	})

	// Overflow subscriber buffer (64) to generate drops.
	for i := 0; i < 80; i++ {
		hub.Publish(Event{Type: EventDebug, Timestamp: base})
	}

	if got := counterValue(t, metrics.ModelRequestsTotal.WithLabelValues("anthropic", "claude-sonnet-4")); got != 1 {
		t.Fatalf("model_requests_total = %v, want 1", got)
	}
	if got := counterValue(t, metrics.ModelErrorsTotal.WithLabelValues("anthropic", "claude-sonnet-4", "rate_limited")); got != 1 {
		t.Fatalf("model_errors_total = %v, want 1", got)
	}
	if got := counterValue(t, metrics.ModelTokensTotal.WithLabelValues("anthropic", "claude-sonnet-4", "prompt")); got != 120 {
		t.Fatalf("model_tokens_total(prompt) = %v, want 120", got)
	}
	if got := counterValue(t, metrics.ModelTokensTotal.WithLabelValues("anthropic", "claude-sonnet-4", "completion")); got != 45 {
		t.Fatalf("model_tokens_total(completion) = %v, want 45", got)
	}
	if got := counterValue(t, metrics.ModelCostUSDTotal.WithLabelValues("anthropic", "claude-sonnet-4")); got != 0.0125 {
		t.Fatalf("model_cost_usd_total = %v, want 0.0125", got)
	}

	if got := counterValue(t, metrics.ToolExecutionsTotal.WithLabelValues("read_file", "success")); got != 1 {
		t.Fatalf("tool_executions_total(read_file, success) = %v, want 1", got)
	}
	if got := counterValue(t, metrics.ToolExecutionsTotal.WithLabelValues("run_shell", "error")); got != 1 {
		t.Fatalf("tool_executions_total(run_shell, error) = %v, want 1", got)
	}
	if got := counterValue(t, metrics.ToolErrorsTotal.WithLabelValues("run_shell", "exit_nonzero")); got != 1 {
		t.Fatalf("tool_errors_total = %v, want 1", got)
	}
	if got := counterValue(t, metrics.ToolDenialsTotal.WithLabelValues("run_shell", "approval_rejected")); got != 1 {
		t.Fatalf("tool_denials_total = %v, want 1", got)
	}
	if got := counterValue(t, metrics.ToolExecutionsTotal.WithLabelValues("run_shell", "denied")); got != 1 {
		t.Fatalf("tool_executions_total(run_shell, denied) = %v, want 1", got)
	}

	wantDrops := float64(hub.DroppedEvents())
	if wantDrops == 0 {
		t.Fatal("expected dropped events > 0")
	}
	if got := counterValue(t, metrics.TelemetryDroppedTotal); got != wantDrops {
		t.Fatalf("telemetry_dropped_events_total = %v, want %v", got, wantDrops)
	}

	// Verify histograms actually recorded samples via Gather.
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	foundModelLat := false
	foundToolLat := false
	for _, mf := range families {
		switch mf.GetName() {
		case "buckley_model_latency_seconds":
			if len(mf.GetMetric()) > 0 && mf.GetMetric()[0].GetHistogram().GetSampleCount() == 1 {
				foundModelLat = true
			}
		case "buckley_tool_latency_seconds":
			var samples uint64
			for _, metric := range mf.GetMetric() {
				samples += metric.GetHistogram().GetSampleCount()
			}
			if samples == 2 {
				foundToolLat = true
			}
		}
	}
	if !foundModelLat {
		t.Fatal("expected buckley_model_latency_seconds to record 1 sample")
	}
	if !foundToolLat {
		t.Fatal("expected buckley_tool_latency_seconds to record 2 samples")
	}
}
