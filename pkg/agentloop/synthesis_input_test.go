package agentloop

import (
	"context"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
)

func TestController_TightInputFinalizesWithoutToolsInOneCall(t *testing.T) {
	withoutTransportBackoff(t)

	toolReq := model.ChatRequest{
		Model: "openrouter/example:free", MaxTokens: 512,
		Messages: []model.Message{
			{Role: "user", Content: strings.Repeat("evidence ", 300)},
			{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "inspection"}}},
			{Role: "tool", ToolCallID: "inspection", Content: strings.Repeat("result ", 400)},
		},
		Tools: []map[string]any{{"name": "inspect"}},
	}
	boundOf := func(r model.ChatRequest) int {
		r.Messages, _ = conversation.ProjectToolResultMessages(r.Messages, 1024)
		b, err := conservativeRequestInputTokenBound(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	probe := &Controller{}
	synthFloor := boundOf(withLowReasoningEffort(probe.prepareFinalizationRequest(toolReq, "the review budget leaves one final synthesis request", nil)))
	inspBound := boundOf(toolReq)
	if inspBound <= 0 || synthFloor <= 0 {
		t.Fatalf("bounds synthesis=%d inspection=%d", synthFloor, inspBound)
	}
	// Tight input: enough for the tools-disabled synthesis request alone,
	// not enough for a tool-enabled inspection request plus the reserved
	// synthesis input. Ample output (5000) is not the limiting factor.
	tightInput := synthFloor + inspBound/2
	budget := NewTokenBudget(tightInput, 5000)

	var captured []model.ChatRequest
	toolExecutions := 0
	ctrl, err := NewController(ControllerConfig{
		TokenBudget:    budget,
		FinalizeOnStop: true,
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return toolReq, nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			captured = append(captured, req)
			if len(req.Tools) > 0 {
				toolExecutions++
			}
			return textResponse("synthesized from existing evidence", model.Usage{PromptTokens: 100, CompletionTokens: 7, TotalTokens: 107}), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := ctrl.Run(t.Context())
	if err != nil {
		t.Fatalf("Run error = %v, want tools-disabled finalization to succeed", err)
	}
	if len(captured) != 1 {
		t.Fatalf("model calls = %d, want exactly 1 (no inspection call, one synthesis call)", len(captured))
	}
	if got := captured[0]; len(got.Tools) != 0 || got.ToolChoice != "none" {
		t.Fatalf("finalization request tools=%v toolChoice=%q, want no tools offered", got.Tools, got.ToolChoice)
	}
	if toolExecutions != 0 {
		t.Fatalf("tool executions = %d, want 0", toolExecutions)
	}
	if result == nil || result.Message.Content != "synthesized from existing evidence" {
		t.Fatalf("result = %#v, want synthesis content", result)
	}
	if result.ModelRequests != 1 {
		t.Fatalf("ModelRequests = %d, want 1", result.ModelRequests)
	}
	if result.Usage.PromptTokens != 100 || result.Usage.CompletionTokens != 7 || result.Usage.TotalTokens != 107 {
		t.Fatalf("usage = %+v, want prompt=100 completion=7 total=107", result.Usage)
	}
	if !result.Termination.FinalizationAttempted {
		t.Fatalf("Termination = %+v, want FinalizationAttempted", result.Termination)
	}
}
