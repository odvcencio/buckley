package agentloop

import (
	"context"
	"errors"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestController_FinalizationUsesLowReasoningEffort(t *testing.T) {
	history := &recordingHistory{}
	modelCalls := 0
	var finalizationEffort string
	ctrl, err := NewController(ControllerConfig{
		Governor:       New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 10, MaxToolCalls: 1}),
		FinalizeOnStop: true,
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{
				Model:     "test-model",
				Messages:  append([]model.Message(nil), history.messages...),
				Reasoning: &model.ReasoningConfig{Effort: "max"},
			}, "search_text"), nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			modelCalls++
			if modelCalls == 1 {
				if req.Reasoning == nil || req.Reasoning.Effort != "max" {
					t.Fatalf("initial request reasoning = %+v, want max", req.Reasoning)
				}
				return toolCallResponse("call-1", "search_text", `{}`, model.Usage{}), nil
			}
			if req.Reasoning != nil {
				finalizationEffort = req.Reasoning.Effort
			}
			return textResponse("final synthesis", model.Usage{}), nil
		}),
		DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) {
			return []ToolOutcome{{Content: "confirmed evidence", Success: true}}, nil
		}),
		History: history,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	result, runErr := ctrl.Run(t.Context())
	if runErr != nil {
		t.Fatalf("Run: %v", runErr)
	}
	if modelCalls != 2 || result.Termination.Kind != "tool_call_limit" {
		t.Fatalf("model_calls=%d termination=%+v, want one tool round and a tool-call-limit synthesis", modelCalls, result.Termination)
	}
	if finalizationEffort != "low" {
		t.Fatalf("finalization reasoning effort = %q, want low", finalizationEffort)
	}
}

func TestController_FinalizationKeepsWorkerEffortOutputAllowance(t *testing.T) {
	history := &recordingHistory{}
	modelCalls := 0
	var finalizationRequest model.ChatRequest
	ctrl, err := NewController(ControllerConfig{
		Governor:       New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 10, MaxToolCalls: 1}),
		FinalizeOnStop: true,
		MaxCostUSD:     100,
		ContextWindow: func(string) int {
			return 400_000
		},
		CostForUsage: func(usage model.Usage) (float64, error) {
			return float64(usage.TotalTokens) / 1000, nil
		},
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{
				Model:     "test-model",
				Messages:  append([]model.Message(nil), history.messages...),
				Reasoning: &model.ReasoningConfig{Effort: "max"},
			}, "search_text"), nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			modelCalls++
			if modelCalls == 1 {
				return toolCallResponse("call-1", "search_text", `{}`, model.Usage{}), nil
			}
			finalizationRequest = req
			return textResponse("final synthesis", model.Usage{}), nil
		}),
		DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) {
			return []ToolOutcome{{Content: "confirmed evidence", Success: true}}, nil
		}),
		History: history,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	result, runErr := ctrl.Run(t.Context())
	if runErr != nil {
		t.Fatalf("Run: %v", runErr)
	}
	if modelCalls != 2 || result.Termination.Kind != "tool_call_limit" {
		t.Fatalf("model_calls=%d termination=%+v, want one tool round and a tool-call-limit synthesis", modelCalls, result.Termination)
	}
	if finalizationRequest.Reasoning == nil || finalizationRequest.Reasoning.Effort != "low" {
		t.Fatalf("finalization reasoning effort = %+v, want low", finalizationRequest.Reasoning)
	}
	if finalizationRequest.MaxTokens != 32_768 {
		t.Fatalf("finalization MaxTokens = %d, want 32768 to preserve the worker's max-effort allowance", finalizationRequest.MaxTokens)
	}
}

func TestController_FinalizationTruncationKeepsLongestAttempt(t *testing.T) {
	const longest = "The worker inspected every relevant package and found the root cause."
	truncatedTexts := []string{
		longest,
		"A later synthesis attempt produced a shorter fragment.",
		"Another shorter partial answer.",
	}
	history := &recordingHistory{}
	modelCalls := 0
	ctrl, err := NewController(ControllerConfig{
		Governor:       New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 10, MaxToolCalls: 1}),
		FinalizeOnStop: true,
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{
				Model:    "test-model",
				Messages: append([]model.Message(nil), history.messages...),
			}, "search_text"), nil
		},
		CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
			modelCalls++
			if modelCalls == 1 {
				return toolCallResponse("call-1", "search_text", `{}`, model.Usage{}), nil
			}
			text := truncatedTexts[modelCalls-2]
			return &model.ChatResponse{
				Choices: []model.Choice{{
					Message:      model.Message{Role: "assistant", Content: text},
					FinishReason: "length",
				}},
				Usage: model.Usage{CompletionTokens: 1, TotalTokens: 1},
			}, nil
		}),
		DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) {
			return []ToolOutcome{{Content: "confirmed evidence", Success: true}}, nil
		}),
		History: history,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	result, runErr := ctrl.Run(t.Context())
	var incomplete *IncompleteTurnError
	if !errors.As(runErr, &incomplete) {
		t.Fatalf("Run error = %v, want IncompleteTurnError", runErr)
	}
	if modelCalls != 4 {
		t.Fatalf("model_calls=%d, want initial tool call and three truncated finalization attempts", modelCalls)
	}
	if result.CompletionStatus != CompletionIncomplete || !result.Partial || result.Content != longest {
		t.Fatalf("result=%+v, want incomplete result preserving longest truncated synthesis %q", result, longest)
	}
	if result.Message.Role != "assistant" || model.ExtractTextContentOrEmpty(result.Message.Content) != longest {
		t.Fatalf("message=%+v, want preserved partial answer %q", result.Message, longest)
	}
	if result.Termination.Kind != "tool_call_limit" || !result.Termination.FinalizationAttempted {
		t.Fatalf("termination=%+v, want a truncated synthesis after a tool-call-limit stop", result.Termination)
	}
	if !strings.Contains(result.Termination.FinalizationError, "truncated at its output limit") ||
		!strings.Contains(runErr.Error(), "truncated at its output limit") {
		t.Fatalf("truncation was not reported by termination and error: termination=%+v err=%v", result.Termination, runErr)
	}
}
