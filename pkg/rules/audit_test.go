package rules

import (
	"path/filepath"
	"testing"
)

func TestAuditTrail_RecordsAndReadsJSONL(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "arbiter-audit.jsonl")
	EnableAuditLog(logPath)
	t.Cleanup(func() { EnableAuditLog("") })

	engine, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	statuses := engine.DomainStatuses()
	if len(statuses) == 0 {
		t.Fatal("expected non-empty DomainStatuses")
	}

	if _, err := EvalMap(engine, "approval", map[string]any{
		"approval.mode": "ask",
		"risk.level":    "high",
	}); err != nil {
		t.Fatalf("EvalMap approval: %v", err)
	}
	if _, err := Eval(engine, "risk", CommandFacts{Command: "git status"}); err != nil {
		t.Fatalf("Eval risk: %v", err)
	}

	ring := RecentAuditEvents(10)
	if len(ring) < 2 {
		t.Fatalf("expected >=2 ring events, got %d", len(ring))
	}
	merged := ReadAuditEvents(logPath, 10)
	if len(merged) < 2 {
		t.Fatalf("expected >=2 merged events, got %d", len(merged))
	}
	foundApproval := false
	for _, ev := range merged {
		if ev.Domain == "approval" && ev.Kind == "rule" {
			foundApproval = true
		}
	}
	if !foundApproval {
		t.Fatalf("expected approval event in %+v", merged)
	}
}
