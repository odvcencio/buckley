package rules

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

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
