package telemetry

import (
	"context"
	"math"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// TracerName identifies Buckley's OpenTelemetry instrumentation scope.
const TracerName = "m31labs.dev/buckley"

var (
	tracerMu       sync.RWMutex
	tracerProvider trace.TracerProvider
)

// SetTracerProvider configures the TracerProvider used by Buckley tracing
// helpers. Passing nil reverts to otel.GetTracerProvider() (which defaults to a
// safe noop provider). Returns a restore function for scoped overrides and tests.
func SetTracerProvider(tp trace.TracerProvider) func() {
	tracerMu.Lock()
	prev := tracerProvider
	tracerProvider = tp
	tracerMu.Unlock()
	return func() {
		tracerMu.Lock()
		tracerProvider = prev
		tracerMu.Unlock()
	}
}

// Tracer returns the configured OpenTelemetry tracer, defaulting safely to the
// global OpenTelemetry tracer provider (noop when no SDK is installed).
func Tracer() trace.Tracer {
	tracerMu.RLock()
	tp := tracerProvider
	tracerMu.RUnlock()
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	if tp == nil {
		tp = noop.NewTracerProvider()
	}
	return tp.Tracer(TracerName)
}

// StartSpan starts a generic OpenTelemetry span using Buckley's tracer.
func StartSpan(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	return Tracer().Start(ctx, name, opts...)
}

// StartTurnSpan starts a span covering an agent turn.
func StartTurnSpan(ctx context.Context, sessionID, turnID string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	spanAttrs := make([]attribute.KeyValue, 0, 2+len(attrs))
	if trimmed := strings.TrimSpace(sessionID); trimmed != "" {
		spanAttrs = append(spanAttrs, attribute.String("buckley.session_id", trimmed))
	}
	if trimmed := strings.TrimSpace(turnID); trimmed != "" {
		spanAttrs = append(spanAttrs, attribute.String("buckley.turn_id", trimmed))
	}
	spanAttrs = append(spanAttrs, attrs...)
	return StartSpan(ctx, "buckley.turn",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(spanAttrs...),
	)
}

// StartModelSpan starts a client span covering an LLM provider request.
func StartModelSpan(ctx context.Context, provider, model string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	spanAttrs := make([]attribute.KeyValue, 0, 2+len(attrs))
	if trimmed := strings.TrimSpace(provider); trimmed != "" {
		spanAttrs = append(spanAttrs, attribute.String("gen_ai.system", trimmed))
	}
	if trimmed := strings.TrimSpace(model); trimmed != "" {
		spanAttrs = append(spanAttrs, attribute.String("gen_ai.request.model", trimmed))
	}
	spanAttrs = append(spanAttrs, attrs...)
	return StartSpan(ctx, "buckley.model.request",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(spanAttrs...),
	)
}

// StartToolSpan starts an internal span covering a tool invocation.
func StartToolSpan(ctx context.Context, toolName, callID string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	spanAttrs := make([]attribute.KeyValue, 0, 2+len(attrs))
	if trimmed := strings.TrimSpace(toolName); trimmed != "" {
		spanAttrs = append(spanAttrs, attribute.String("buckley.tool.name", trimmed))
	}
	if trimmed := strings.TrimSpace(callID); trimmed != "" {
		spanAttrs = append(spanAttrs, attribute.String("buckley.tool.call_id", trimmed))
	}
	spanAttrs = append(spanAttrs, attrs...)
	return StartSpan(ctx, "buckley.tool.execute",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(spanAttrs...),
	)
}

// RecordSpanError marks a span as errored when err is non-nil.
func RecordSpanError(span trace.Span, err error) {
	if span == nil || err == nil {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// RecordModelUsage attaches token usage and USD cost attributes to a model span.
func RecordModelUsage(span trace.Span, promptTokens, completionTokens int, costUSD float64) {
	if span == nil {
		return
	}
	attrs := make([]attribute.KeyValue, 0, 3)
	if promptTokens > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.usage.input_tokens", promptTokens))
	}
	if completionTokens > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.usage.output_tokens", completionTokens))
	}
	if costUSD > 0 && !math.IsNaN(costUSD) && !math.IsInf(costUSD, 0) {
		attrs = append(attrs, attribute.Float64("buckley.cost_usd", costUSD))
	}
	if len(attrs) > 0 {
		span.SetAttributes(attrs...)
	}
}
