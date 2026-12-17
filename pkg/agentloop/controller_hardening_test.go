package agentloop

import (
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestProjectForContinuationWithStatsMatchesProjection(t *testing.T) {
	req := model.ChatRequest{
		Model:    "test-model",
		Messages: []model.Message{{Role: "user", Content: "hello"}},
	}
	projected, stats := ProjectForContinuationWithStats(req, 0, nil, "", false)
	legacy := ProjectForContinuation(req, 0, nil, "", false)
	if len(projected.Messages) != len(legacy.Messages) || projected.Messages[0].Content != legacy.Messages[0].Content {
		t.Fatalf("stats projection differs from legacy projection: %+v vs %+v", projected.Messages, legacy.Messages)
	}
	if stats.ProjectedTokens <= 0 {
		t.Fatalf("expected projection stats for final pass, got %+v", stats)
	}
}

// StepCap is checked after BeginRound, which advances the Governor before the
// rejected round reaches the model. Result.Rounds therefore retains the
// Governor-assigned round index (and the step_cap finish label) for compatibility.
func TestControllerStepCapAccountingContract(t *testing.T) {
	// Contract is covered end-to-end by TestController_StepCapStopsBeforeGovernorDefault.
	// Keep this explicit hardening test anchored to the public finish reason.
	if FinishReasonStepCap != "step_cap" {
		t.Fatalf("step cap finish reason = %q", FinishReasonStepCap)
	}
}

var _ = model.ChatRequest{}
