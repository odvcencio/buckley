package agentloop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestController_TruncatedThinkingRetriesAtLowEffort(t *testing.T) {
	history := &recordingHistory{}
	var efforts []string
	calls := 0
	ctrl, err := NewController(ControllerConfig{
		Governor: New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 10, MaxToolCalls: 10}),
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{
				Model:     "test-model",
				Messages:  append([]model.Message(nil), history.messages...),
				Reasoning: &model.ReasoningConfig{Effort: "xhigh"},
			}), nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			calls++
			efforts = append(efforts, req.Reasoning.Effort)
			if calls == 1 {
				return &model.ChatResponse{
					Choices: []model.Choice{{Message: model.Message{Role: "assistant", Reasoning: "still thinking"}, FinishReason: "length"}},
					Usage:   model.Usage{CompletionTokens: 10, TotalTokens: 10},
				}, nil
			}
			return textResponse("answer", model.Usage{CompletionTokens: 2, TotalTokens: 2}), nil
		}),
		DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) { return nil, nil }),
		History:       history,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ctrl.Run(t.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Content != "answer" || calls != 2 {
		t.Fatalf("result = %q after %d calls, want the retried answer", result.Content, calls)
	}
	if efforts[0] != "xhigh" || efforts[1] != "low" {
		t.Fatalf("efforts = %v, want the retry at low effort", efforts)
	}
	if result.Usage.TotalTokens != 12 {
		t.Fatalf("usage = %d tokens, want both calls counted", result.Usage.TotalTokens)
	}
}

func TestController_TruncatedThinkingSurfacesReasoningWhenRetriesRunOut(t *testing.T) {
	history := &recordingHistory{}
	ctrl, err := NewController(ControllerConfig{
		Governor: New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 10, MaxToolCalls: 10}),
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{Model: "test-model", Messages: append([]model.Message(nil), history.messages...)}), nil
		},
		CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
			return &model.ChatResponse{
				Choices: []model.Choice{{Message: model.Message{Role: "assistant", Reasoning: "the plan so far"}, FinishReason: "length"}},
				Usage:   model.Usage{CompletionTokens: 10, TotalTokens: 10},
			}, nil
		}),
		DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) { return nil, nil }),
		History:       history,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := ctrl.Run(t.Context())
	if result.CompletionStatus == CompletionConclusive || !result.Partial || result.Content != reasoningTraceNotice+"the plan so far" {
		t.Fatalf("result = %+v, want the reasoning trace as an incomplete result", result)
	}
}

func TestWithLowReasoningEffort(t *testing.T) {
	tests := []struct {
		name string
		in   *model.ReasoningConfig
		want string
	}{
		{"high drops", &model.ReasoningConfig{Effort: "high"}, "low"},
		{"minimal stays", &model.ReasoningConfig{Effort: "minimal"}, "minimal"},
		{"unset stays", &model.ReasoningConfig{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := tt.in.Effort
			got := withLowReasoningEffort(model.ChatRequest{Reasoning: tt.in})
			if got.Reasoning.Effort != tt.want || tt.in.Effort != original {
				t.Fatalf("effort = %q (input now %q), want %q without mutating the input", got.Reasoning.Effort, tt.in.Effort, tt.want)
			}
		})
	}
}

func TestTransientRoundError(t *testing.T) {
	policy := errors.New("route changed before retry")
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"eof", io.ErrUnexpectedEOF, true},
		{"wrapped eof", fmt.Errorf("stream: %w", io.ErrUnexpectedEOF), true},
		{"joined transients", errors.Join(io.EOF, io.ErrUnexpectedEOF), true},
		{"joined with policy stop", errors.Join(io.ErrUnexpectedEOF, policy), false},
		{"wrapped join with policy stop", fmt.Errorf("stream turn: %w", errors.Join(io.ErrUnexpectedEOF, policy)), false},
		{"policy stop", policy, false},
	}
	for _, tt := range tests {
		if got := transientRoundError(tt.err); got != tt.want {
			t.Errorf("%s: transientRoundError() = %v, want %v", tt.name, got, tt.want)
		}
	}
}
