package agentloop

import (
	"context"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func runCostBoundedOutputAllowanceTest(t *testing.T, request model.ChatRequest, contextWindow int) model.ChatRequest {
	t.Helper()

	var captured model.ChatRequest
	controller, err := NewController(ControllerConfig{
		MaxCostUSD: 100,
		ContextWindow: func(string) int {
			return contextWindow
		},
		CostForUsage: func(usage model.Usage) (float64, error) {
			return float64(usage.TotalTokens) / 1000, nil
		},
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return request, nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			captured = req
			return textResponse("done", model.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return captured
}

func TestController_CostBoundedHighEffortOutputAllowance(t *testing.T) {
	request := model.ChatRequest{
		Model:     "test-model",
		Messages:  []model.Message{{Role: "user", Content: "think carefully and answer"}},
		Reasoning: &model.ReasoningConfig{Effort: " MAX \t"},
	}
	captured := runCostBoundedOutputAllowanceTest(t, request, 100_000)
	if captured.MaxTokens != 32_768 {
		t.Fatalf("MaxTokens = %d, want 32768 for max reasoning effort", captured.MaxTokens)
	}
}

func TestController_CostBoundedMediumEffortKeepsDefaultOutputAllowance(t *testing.T) {
	request := model.ChatRequest{
		Model:     "test-model",
		Messages:  []model.Message{{Role: "user", Content: "think and answer"}},
		Reasoning: &model.ReasoningConfig{Effort: "medium"},
	}
	captured := runCostBoundedOutputAllowanceTest(t, request, 100_000)
	if captured.MaxTokens != fallbackCostBoundedOutputTokens {
		t.Fatalf("MaxTokens = %d, want %d for medium reasoning effort", captured.MaxTokens, fallbackCostBoundedOutputTokens)
	}
}

func TestController_CostBoundedExplicitMaxTokensWinsAtHighEffort(t *testing.T) {
	request := model.ChatRequest{
		Model:     "test-model",
		Messages:  []model.Message{{Role: "user", Content: "think carefully and answer"}},
		MaxTokens: 2048,
		Reasoning: &model.ReasoningConfig{Effort: "max"},
	}
	captured := runCostBoundedOutputAllowanceTest(t, request, 100_000)
	if captured.MaxTokens != request.MaxTokens {
		t.Fatalf("MaxTokens = %d, want explicit request allowance %d", captured.MaxTokens, request.MaxTokens)
	}
}

func TestController_CostBoundedHighEffortOutputAllowanceRespectsRemainingContext(t *testing.T) {
	request := model.ChatRequest{
		Model:     "test-model",
		Messages:  []model.Message{{Role: "user", Content: "think carefully and answer"}},
		Reasoning: &model.ReasoningConfig{Effort: "high"},
	}
	captured := runCostBoundedOutputAllowanceTest(t, request, 8192)
	if captured.MaxTokens <= lowEffortOutputTokens || captured.MaxTokens >= 32_768 {
		t.Fatalf("MaxTokens = %d, want remaining-context clamp between %d and %d", captured.MaxTokens, lowEffortOutputTokens, 32_768)
	}
}
