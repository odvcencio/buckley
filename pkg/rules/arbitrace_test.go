package rules

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"m31labs.dev/arbiter/govern"
)

func TestSummarizeArbitrace_CountsDispositions(t *testing.T) {
	trace := &govern.Arbitrace{}
	trace.Append("allow-check", true, "passed")
	trace.Append("deny-check", false, "denied")
	trace.AppendDeferredScoped("pre", "tool", "agent", "write", "file.go", "approval", "waiting")

	summary := SummarizeArbitrace("complexity", trace)
	if summary.Domain != "complexity" {
		t.Fatalf("domain = %q, want complexity", summary.Domain)
	}
	if summary.TotalSteps != 3 || summary.PassedSteps != 1 || summary.FailedSteps != 1 || summary.DeferredSteps != 1 {
		t.Fatalf("unexpected counts: %+v", summary)
	}
	// Mutating original trace must not mutate summary.
	trace.Steps[0].Check = "mutated"
	if summary.Steps[0].Check != "allow-check" {
		t.Fatalf("summary steps were not detached from trace")
	}
}

func TestEval_LogsErrorOnUnknownDomain(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e := mustNewTestEngine(t)
	if _, err := Eval(e, "nonexistent-domain", TaskFacts{}); err == nil {
		t.Fatal("expected error for unknown domain")
	}
	if !strings.Contains(buf.String(), "arbiter rule evaluation failed") || !strings.Contains(buf.String(), "nonexistent-domain") {
		t.Fatalf("expected structured slog warning, got %q", buf.String())
	}
}

func TestEvalGoverned_RecordsArbitraceSummary(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	var recorded []ArbitraceSummary
	e, err := NewEngine(WithArbitraceSink(func(summary ArbitraceSummary) {
		recorded = append(recorded, summary)
	}))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	matched, trace, err := EvalGoverned(e, "complexity", TaskFacts{WordCount: 3}, map[string]any{"actor": "test"})
	if err != nil {
		t.Fatalf("EvalGoverned: %v", err)
	}
	if len(matched) == 0 {
		t.Fatal("expected matched rule")
	}
	if trace == nil {
		t.Fatal("expected non-nil Arbitrace")
	}
	if len(recorded) != 1 {
		t.Fatalf("recorded summaries = %d, want 1", len(recorded))
	}
	if recorded[0].Domain != "complexity" {
		t.Fatalf("recorded domain = %q, want complexity", recorded[0].Domain)
	}
	if !strings.Contains(buf.String(), "arbiter governed evaluation trace") {
		t.Fatalf("expected debug trace log, got %q", buf.String())
	}
}
