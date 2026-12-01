package telemetry

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	metricsNamespace    = "buckley"
	maxMetricLabelLen   = 128
	maxInFlightTracked  = 4096
	unknownMetricLabel  = "unknown"
)

var (
	defaultMetricsOnce sync.Once
	defaultMetricsInst *Metrics
)

// Metrics exposes Prometheus counters and histograms for Buckley's model, tool,
// and telemetry hub runtime.
type Metrics struct {
	ModelRequestsTotal *prometheus.CounterVec
	ModelErrorsTotal   *prometheus.CounterVec
	ModelLatency       *prometheus.HistogramVec
	ModelTokensTotal   *prometheus.CounterVec
	ModelCostUSDTotal  *prometheus.CounterVec

	ToolExecutionsTotal *prometheus.CounterVec
	ToolErrorsTotal     *prometheus.CounterVec
	ToolDenialsTotal    *prometheus.CounterVec
	ToolLatency         *prometheus.HistogramVec

	TelemetryDroppedTotal       prometheus.Counter
	TelemetryDroppedByTypeTotal *prometheus.CounterVec

	mu           sync.Mutex
	modelStarts  map[string]time.Time
	toolStarts   map[string]time.Time
}

// DefaultMetrics returns the process-wide Metrics registered on
// prometheus.DefaultRegisterer.
func DefaultMetrics() *Metrics {
	defaultMetricsOnce.Do(func() {
		defaultMetricsInst = NewMetrics(prometheus.DefaultRegisterer)
	})
	return defaultMetricsInst
}

// NewMetrics constructs and registers a Metrics set on reg. If reg is nil,
// metrics are created unregistered.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	factory := promauto.With(reg)
	return &Metrics{
		ModelRequestsTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "model_requests_total",
			Help:      "Total model requests initiated by Buckley.",
		}, []string{"provider", "model"}),
		ModelErrorsTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "model_errors_total",
			Help:      "Total model request errors.",
		}, []string{"provider", "model", "error_code"}),
		ModelLatency: factory.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: metricsNamespace,
			Name:      "model_latency_seconds",
			Help:      "Model request latency in seconds.",
			Buckets:   []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
		}, []string{"provider", "model"}),
		ModelTokensTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "model_tokens_total",
			Help:      "Total model tokens consumed by kind (prompt, completion).",
		}, []string{"provider", "model", "kind"}),
		ModelCostUSDTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "model_cost_usd_total",
			Help:      "Cumulative model cost in USD.",
		}, []string{"provider", "model"}),

		ToolExecutionsTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "tool_executions_total",
			Help:      "Total tool executions by outcome status (success, error, denied).",
		}, []string{"tool", "status"}),
		ToolErrorsTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "tool_errors_total",
			Help:      "Total tool execution errors.",
		}, []string{"tool", "error_code"}),
		ToolDenialsTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "tool_denials_total",
			Help:      "Total tool executions denied by policy or approval gates.",
		}, []string{"tool", "reason"}),
		ToolLatency: factory.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: metricsNamespace,
			Name:      "tool_latency_seconds",
			Help:      "Tool execution latency in seconds.",
			Buckets:   []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"tool"}),

		TelemetryDroppedTotal: factory.NewCounter(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "telemetry_dropped_events_total",
			Help:      "Total telemetry events dropped due to full subscriber buffers.",
		}),
		TelemetryDroppedByTypeTotal: factory.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Name:      "telemetry_dropped_events_by_type_total",
			Help:      "Total telemetry events dropped per event type.",
		}, []string{"type"}),

		modelStarts: make(map[string]time.Time),
		toolStarts:  make(map[string]time.Time),
	}
}

// AttachHub wires m to observe all published and dropped events from hub.
// Calling AttachHub multiple times for the same (m, hub) pair is a no-op.
func (m *Metrics) AttachHub(hub *Hub) {
	if m == nil || hub == nil {
		return
	}
	if !hub.claimAttachment(m) {
		return
	}
	hub.AddEventHook(m.ObserveEvent)
	hub.AddDropHook(func(event Event) {
		m.RecordDroppedEvent(event.Type)
	})
}

// RecordModelRequest increments the model request counter.
func (m *Metrics) RecordModelRequest(provider, model string) {
	if m == nil {
		return
	}
	m.ModelRequestsTotal.WithLabelValues(normalizeLabel(provider), normalizeLabel(model)).Inc()
}

// RecordModelError increments the model error counter.
func (m *Metrics) RecordModelError(provider, model, errorCode string) {
	if m == nil {
		return
	}
	m.ModelErrorsTotal.WithLabelValues(normalizeLabel(provider), normalizeLabel(model), normalizeLabel(errorCode)).Inc()
}

// RecordModelLatency records a model call duration.
func (m *Metrics) RecordModelLatency(provider, model string, d time.Duration) {
	if m == nil || d < 0 {
		return
	}
	m.ModelLatency.WithLabelValues(normalizeLabel(provider), normalizeLabel(model)).Observe(d.Seconds())
}

// RecordModelTokens adds prompt and completion token counts.
func (m *Metrics) RecordModelTokens(provider, model string, promptTokens, completionTokens int) {
	if m == nil {
		return
	}
	p := normalizeLabel(provider)
	mod := normalizeLabel(model)
	if promptTokens > 0 {
		m.ModelTokensTotal.WithLabelValues(p, mod, "prompt").Add(float64(promptTokens))
	}
	if completionTokens > 0 {
		m.ModelTokensTotal.WithLabelValues(p, mod, "completion").Add(float64(completionTokens))
	}
}

// RecordModelCost adds positive finite USD cost.
func (m *Metrics) RecordModelCost(provider, model string, costUSD float64) {
	if m == nil || costUSD <= 0 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
		return
	}
	m.ModelCostUSDTotal.WithLabelValues(normalizeLabel(provider), normalizeLabel(model)).Add(costUSD)
}

// RecordToolExecution records a tool outcome ("success", "error", or "denied")
// and optionally its duration when d >= 0.
func (m *Metrics) RecordToolExecution(tool, status string, d time.Duration) {
	if m == nil {
		return
	}
	t := normalizeLabel(tool)
	m.ToolExecutionsTotal.WithLabelValues(t, normalizeLabel(status)).Inc()
	if d >= 0 {
		m.ToolLatency.WithLabelValues(t).Observe(d.Seconds())
	}
}

// RecordToolError increments the tool error counter.
func (m *Metrics) RecordToolError(tool, errorCode string) {
	if m == nil {
		return
	}
	m.ToolErrorsTotal.WithLabelValues(normalizeLabel(tool), normalizeLabel(errorCode)).Inc()
}

// RecordToolDenial increments the tool denial counter.
func (m *Metrics) RecordToolDenial(tool, reason string) {
	if m == nil {
		return
	}
	m.ToolDenialsTotal.WithLabelValues(normalizeLabel(tool), normalizeLabel(reason)).Inc()
}

// RecordDroppedEvent increments the telemetry drop counters.
func (m *Metrics) RecordDroppedEvent(eventType EventType) {
	if m == nil {
		return
	}
	m.TelemetryDroppedTotal.Inc()
	m.TelemetryDroppedByTypeTotal.WithLabelValues(normalizeLabel(string(eventType))).Inc()
}

// ObserveEvent updates Prometheus metrics from a published telemetry event.
func (m *Metrics) ObserveEvent(event Event) {
	if m == nil {
		return
	}
	ts := event.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	switch event.Type {
	case EventAgentModelRequest:
		provider, model := extractModelLabels(event.Data)
		m.RecordModelRequest(provider, model)
		m.trackStart(m.modelStarts, modelCorrelationKey(event), ts)

	case EventAgentModelResponse:
		provider, model := extractModelLabels(event.Data)
		if d, ok := extractDuration(event.Data); ok {
			m.RecordModelLatency(provider, model, d)
		} else if start, ok := m.popStart(m.modelStarts, modelCorrelationKey(event)); ok && !ts.Before(start) {
			m.RecordModelLatency(provider, model, ts.Sub(start))
		}
		prompt := extractInt(event.Data, "prompt_tokens", "input_tokens")
		completion := extractInt(event.Data, "completion_tokens", "output_tokens")
		m.RecordModelTokens(provider, model, prompt, completion)
		if cost, ok := extractFloat(event.Data, "cost_usd", "cost"); ok {
			m.RecordModelCost(provider, model, cost)
		}

	case EventAgentModelError:
		provider, model := extractModelLabels(event.Data)
		errCode := firstString(event.Data, "error_code")
		if errCode == "" {
			errCode = "model_error"
		}
		m.RecordModelError(provider, model, errCode)
		if d, ok := extractDuration(event.Data); ok {
			m.RecordModelLatency(provider, model, d)
		} else if start, ok := m.popStart(m.modelStarts, modelCorrelationKey(event)); ok && !ts.Before(start) {
			m.RecordModelLatency(provider, model, ts.Sub(start))
		}

	case EventModelStreamStarted:
		provider, model := extractModelLabels(event.Data)
		m.RecordModelRequest(provider, model)
		m.trackStart(m.modelStarts, "stream:"+event.SessionID, ts)

	case EventModelStreamEnded:
		provider, model := extractModelLabels(event.Data)
		if d, ok := extractDuration(event.Data); ok {
			m.RecordModelLatency(provider, model, d)
		} else if start, ok := m.popStart(m.modelStarts, "stream:"+event.SessionID); ok && !ts.Before(start) {
			m.RecordModelLatency(provider, model, ts.Sub(start))
		}

	case EventTokenUsageUpdated:
		provider, model := extractModelLabels(event.Data)
		prompt := extractInt(event.Data, "prompt_tokens", "input_tokens")
		completion := extractInt(event.Data, "completion_tokens", "output_tokens")
		m.RecordModelTokens(provider, model, prompt, completion)

	case EventCostUpdated:
		provider, model := extractModelLabels(event.Data)
		if cost, ok := extractFloat(event.Data, "delta_usd", "cost_usd", "cost"); ok {
			m.RecordModelCost(provider, model, cost)
		}

	case EventToolStarted, EventAgentToolStarted:
		if key := toolCorrelationKey(event); key != "" {
			m.trackStart(m.toolStarts, key, ts)
		}

	case EventToolCompleted, EventAgentToolResult:
		tool := extractToolName(event.Data)
		d := m.resolveToolDuration(event, ts)
		if denied, reason := isToolDenial(event.Data); denied {
			m.RecordToolDenial(tool, reason)
			m.RecordToolExecution(tool, "denied", d)
			return
		}
		if success, hasSuccess := event.Data["success"].(bool); hasSuccess && !success {
			errCode := firstString(event.Data, "error_code")
			if errCode == "" {
				errCode = "tool_error"
			}
			m.RecordToolError(tool, errCode)
			m.RecordToolExecution(tool, "error", d)
			return
		}
		m.RecordToolExecution(tool, "success", d)

	case EventToolFailed, EventAgentToolError:
		tool := extractToolName(event.Data)
		d := m.resolveToolDuration(event, ts)
		if denied, reason := isToolDenial(event.Data); denied {
			m.RecordToolDenial(tool, reason)
			m.RecordToolExecution(tool, "denied", d)
			return
		}
		errCode := firstString(event.Data, "error_code")
		if errCode == "" {
			errCode = "tool_error"
		}
		m.RecordToolError(tool, errCode)
		m.RecordToolExecution(tool, "error", d)
	}
}

func (m *Metrics) resolveToolDuration(event Event, ts time.Time) time.Duration {
	if d, ok := extractDuration(event.Data); ok {
		return d
	}
	if key := toolCorrelationKey(event); key != "" {
		if start, ok := m.popStart(m.toolStarts, key); ok && !ts.Before(start) {
			return ts.Sub(start)
		}
	}
	return -1
}

func (m *Metrics) trackStart(store map[string]time.Time, key string, ts time.Time) {
	if key == "" {
		return
	}
	m.mu.Lock()
	if len(store) >= maxInFlightTracked {
		clear(store)
	}
	store[key] = ts
	m.mu.Unlock()
}

func (m *Metrics) popStart(store map[string]time.Time, key string) (time.Time, bool) {
	if key == "" {
		return time.Time{}, false
	}
	m.mu.Lock()
	ts, ok := store[key]
	if ok {
		delete(store, key)
	}
	m.mu.Unlock()
	return ts, ok
}

func modelCorrelationKey(event Event) string {
	stepID := firstString(event.Data, "step_id")
	turnID := firstString(event.Data, "turn_id")
	if stepID != "" {
		return event.SessionID + ":" + turnID + ":" + stepID
	}
	if turnID != "" {
		return event.SessionID + ":" + turnID
	}
	return event.SessionID
}

func toolCorrelationKey(event Event) string {
	if callID := firstString(event.Data, "call_id", "tool_call_id"); callID != "" {
		return callID
	}
	if strings.TrimSpace(event.TaskID) != "" {
		return event.TaskID
	}
	return ""
}

func extractModelLabels(data map[string]any) (provider, model string) {
	provider = firstString(data, "provider", "provider_id")
	model = firstString(data, "model", "response_model", "selected_model", "requested_model", "model_id")
	return provider, model
}

func extractToolName(data map[string]any) string {
	return firstString(data, "tool", "toolName", "tool_name", "name")
}

func isToolDenial(data map[string]any) (bool, string) {
	if data == nil {
		return false, ""
	}
	if denied, ok := data["denied"].(bool); ok && denied {
		reason := firstString(data, "denial_reason", "reason", "error_code")
		if reason == "" {
			reason = "policy_denied"
		}
		return true, reason
	}
	status := strings.ToLower(firstString(data, "status"))
	if status == "denied" {
		reason := firstString(data, "denial_reason", "reason", "error_code")
		if reason == "" {
			reason = "denied"
		}
		return true, reason
	}
	errCode := strings.ToLower(firstString(data, "error_code"))
	if strings.Contains(errCode, "denied") || errCode == "approval_rejected" {
		return true, errCode
	}
	errText := strings.ToLower(firstString(data, "error"))
	if strings.Contains(errText, "permission denied") || strings.Contains(errText, "approval denied") || strings.Contains(errText, "policy denied") {
		return true, "permission_denied"
	}
	return false, ""
}

func firstString(data map[string]any, keys ...string) string {
	if data == nil {
		return ""
	}
	for _, key := range keys {
		if raw, ok := data[key]; ok {
			if s, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func extractInt(data map[string]any, keys ...string) int {
	if data == nil {
		return 0
	}
	for _, key := range keys {
		raw, ok := data[key]
		if !ok {
			continue
		}
		switch v := raw.(type) {
		case int:
			return v
		case int64:
			return int(v)
		case int32:
			return int(v)
		case float64:
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				return int(v)
			}
		}
	}
	return 0
}

func extractFloat(data map[string]any, keys ...string) (float64, bool) {
	if data == nil {
		return 0, false
	}
	for _, key := range keys {
		raw, ok := data[key]
		if !ok {
			continue
		}
		switch v := raw.(type) {
		case float64:
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				return v, true
			}
		case float32:
			f := float64(v)
			if !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, true
			}
		case int:
			return float64(v), true
		case int64:
			return float64(v), true
		}
	}
	return 0, false
}

func extractDuration(data map[string]any) (time.Duration, bool) {
	if data == nil {
		return 0, false
	}
	if sec, ok := extractFloat(data, "duration_seconds", "latency_seconds"); ok && sec >= 0 {
		return time.Duration(sec * float64(time.Second)), true
	}
	if ms, ok := extractFloat(data, "duration_ms", "latency_ms", "elapsed_ms"); ok && ms >= 0 {
		return time.Duration(ms * float64(time.Millisecond)), true
	}
	if d, ok := data["duration"].(time.Duration); ok && d >= 0 {
		return d, true
	}
	return 0, false
}

func normalizeLabel(value string) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(value, ""))
	if trimmed == "" {
		return unknownMetricLabel
	}
	if len(trimmed) > maxMetricLabelLen {
		return trimmed[:maxMetricLabelLen]
	}
	return trimmed
}
