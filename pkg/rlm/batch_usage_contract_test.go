package rlm

import (
	"reflect"
	"testing"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/transparency"
)

func TestCloneBatchResultPreservesRichUsageAndPointerIsolation(t *testing.T) {
	reasoning := 5
	cached := 7
	original := BatchResult{TaskID: "task-1", Usage: transparency.TokenUsage{
		Input:                     10,
		Output:                    4,
		ReportedTotal:             14,
		ReportedReasoning:         &reasoning,
		ReportedCachedInput:       &cached,
		UsageEvidenceMissing:      true,
		ReportedCacheWrite:        2,
		ReportedUsageInconsistent: true,
	}}
	cloned := cloneBatchResult(original)
	if !reflect.DeepEqual(cloned.Usage, original.Usage) {
		t.Fatalf("cloned usage = %#v, want %#v", cloned.Usage, original.Usage)
	}
	*original.Usage.ReportedReasoning = 99
	*original.Usage.ReportedCachedInput = 100
	if *cloned.Usage.ReportedReasoning != 5 || *cloned.Usage.ReportedCachedInput != 7 {
		t.Fatalf("clone aliases optional usage fields: %+v", cloned.Usage)
	}
}

func TestBatchResultUsageAggregationUsesAddTokenUsage(t *testing.T) {
	reasoning := 2
	first := transparency.TokenUsage{Input: 100, Output: 50, ReportedTotal: 150, ReportedReasoning: &reasoning}
	second := transparency.TokenUsage{UsageEvidenceMissing: true, ReportedCacheWrite: 3}
	var got transparency.TokenUsage
	got = transparency.AddTokenUsage(got, first)
	got = transparency.AddTokenUsage(got, second)
	if got.Total() != 150 || got.ReportedReasoning == nil || *got.ReportedReasoning != 2 || !got.UsageEvidenceMissing || got.ReportedCacheWrite != 3 {
		t.Fatalf("aggregated usage = %+v, want rich fields preserved", got)
	}
}

func TestBatchResult_AppendAttemptEvidenceIsolatedAcrossRetries(t *testing.T) {
	var result BatchResult
	code := 1
	nested := map[string]any{"code": code}
	calls := []SubAgentToolCall{{Data: map[string]any{"nested": []any{nested}}}}
	evidence := []model.CommandExecutionEvidence{{ExitCode: &code}}
	executions := []model.ExecutionIdentity{{ResponseID: "first"}}
	result.appendAttemptEvidence(calls, evidence, executions)
	code, nested["code"], executions[0].ResponseID = 0, 0, "second"
	result.appendAttemptEvidence(calls, evidence, executions)
	copy := cloneBatchResult(result)
	*result.ExecutionEvidence[0].ExitCode = 9
	result.ToolCalls[0].Data["nested"].([]any)[0].(map[string]any)["code"] = 9
	result.ModelExecutions[0].ResponseID = "changed"
	for i, id := range []string{"first", "second"} {
		got := copy.ToolCalls[i].Data["nested"].([]any)[0].(map[string]any)["code"]
		if got != 1-i || *copy.ExecutionEvidence[i].ExitCode != 1-i || copy.ModelExecutions[i].ResponseID != id {
			t.Fatalf("attempt %d evidence changed in %+v", i, copy)
		}
	}
}
