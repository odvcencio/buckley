package oneshot

import (
	"context"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/transparency"
)

type spendingAgentExecutor struct {
	inner      *scriptedAgentExecutor
	seenBudget *agentloop.RequestBudget
}

func (s *spendingAgentExecutor) Run(ctx context.Context, system string, task string, allowedTools []string, opts AgentExecutionOpts) (*AgentResult, error) {
	s.seenBudget = opts.RequestBudget
	if opts.RequestBudget != nil {
		ctrl, err := agentloop.NewController(agentloop.ControllerConfig{
			RequestBudget: opts.RequestBudget,
			BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
				return model.ChatRequest{Model: "example:free", MaxTokens: 100}, nil
			},
			CallModel: agentloop.ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
				return &model.ChatResponse{Choices: []model.Choice{{Message: model.Message{Role: "assistant", Content: "Done"}, FinishReason: "stop"}}}, nil
			}),
		})
		if err != nil {
			return nil, err
		}
		if _, err := ctrl.Run(ctx); err != nil {
			return nil, err
		}
	}
	return s.inner.Run(ctx, system, task, allowedTools, opts)
}

func TestRunAgent_RequestBudgetDepletedBeforeFirstRun(t *testing.T) {
	runner := &scriptedAgentExecutor{responses: []string{"valid"}}
	framework := NewFramework(nil, nil).WithAgentRunner(runner)
	result, err := framework.RunAgent(context.Background(), validatingAgentDefinition{}, AgentRunOpts{
		UserPrompt: "review", MaxRetries: 2, RequestBudget: &agentloop.RequestBudget{},
	})
	if err == nil || !strings.Contains(err.Error(), "model request budget exhausted") {
		t.Fatalf("err = %v, want budget exhausted", err)
	}
	if result == nil || !result.Incomplete || !strings.Contains(result.IncompleteReason, "model request budget exhausted") {
		t.Fatalf("result = %#v, want incomplete with budget diagnostic", result)
	}
	if result.Attempts != 0 || result.PrimaryAttempts != 0 || len(runner.prompts) != 0 {
		t.Fatalf("attempts=%d primary=%d prompts=%d, want 0/0/0", result.Attempts, result.PrimaryAttempts, len(runner.prompts))
	}
}

func TestRunAgent_RequestBudgetLastSlotPrimaryBeforeCritic(t *testing.T) {
	budget := agentloop.NewRequestBudget(1)
	inner := &scriptedAgentExecutor{responses: []string{"approve", "request-changes"}, traces: []*transparency.Trace{newTestAgentTrace("primary-1", 100, 10, 0.01)}}
	runner := &spendingAgentExecutor{inner: inner}
	framework := NewFramework(nil, nil).WithAgentRunner(runner)
	result, err := framework.RunAgent(context.Background(), criticAgentDefinition{}, AgentRunOpts{
		MaxRetries: 1, RequestBudget: budget,
	})
	if err == nil || !strings.Contains(err.Error(), "model request budget exhausted") {
		t.Fatalf("err = %v, want budget exhausted", err)
	}
	if runner.seenBudget != budget {
		t.Fatalf("runner RequestBudget = %p, want actual opts budget %p", runner.seenBudget, budget)
	}
	if budget.Remaining() != 0 {
		t.Fatalf("remaining = %d, want 0 (last slot consumed)", budget.Remaining())
	}
	if result.Trace == nil || len(result.Trace.Attempts) != 1 {
		t.Fatalf("trace = %#v, want primary trace surviving before critic", result.Trace)
	}
	if len(inner.prompts) != 1 {
		t.Fatalf("runner invocations = %d, want 1 (no critic)", len(inner.prompts))
	}
	if result.Value != "approve" || !result.Incomplete {
		t.Fatalf("result.Value=%#v incomplete=%v, want primary preserved and incomplete", result.Value, result.Incomplete)
	}
	if result.Attempts != 1 || result.PrimaryAttempts != 1 || result.CriticAttempts != 0 {
		t.Fatalf("attempts=%d primary=%d critic=%d, want 1/1/0", result.Attempts, result.PrimaryAttempts, result.CriticAttempts)
	}
	if result.IncompleteReason == "" || !strings.Contains(result.IncompleteReason, "model request budget exhausted") {
		t.Fatalf("IncompleteReason = %q, want budget diagnostic", result.IncompleteReason)
	}
}

func TestRunAgent_RequestBudgetLastSlotBeforeValidationRetry(t *testing.T) {
	budget := agentloop.NewRequestBudget(1)
	inner := &scriptedAgentExecutor{responses: []string{"incomplete", "valid"}, traces: []*transparency.Trace{newTestAgentTrace("primary-1", 100, 10, 0.01)}}
	runner := &spendingAgentExecutor{inner: inner}
	framework := NewFramework(nil, nil).WithAgentRunner(runner)
	result, err := framework.RunAgent(context.Background(), validatingAgentDefinition{}, AgentRunOpts{
		UserPrompt: "review", MaxRetries: 2, RequestBudget: budget,
	})
	if err == nil || !strings.Contains(err.Error(), "model request budget exhausted") || !strings.Contains(err.Error(), "missing coverage evidence") {
		t.Fatalf("err = %v, want budget exhausted and original validation cause", err)
	}
	if runner.seenBudget != budget {
		t.Fatalf("runner RequestBudget = %p, want actual opts budget %p", runner.seenBudget, budget)
	}
	if budget.Remaining() != 0 {
		t.Fatalf("remaining = %d, want 0 (last slot consumed)", budget.Remaining())
	}
	if len(inner.prompts) != 1 {
		t.Fatalf("runner invocations = %d, want 1 (no retry)", len(inner.prompts))
	}
	if result.Attempts != 1 || result.PrimaryAttempts != 1 || result.CriticAttempts != 0 {
		t.Fatalf("attempts=%d primary=%d critic=%d, want 1/1/0", result.Attempts, result.PrimaryAttempts, result.CriticAttempts)
	}
	if !result.Incomplete || result.IncompleteReason == "" || !strings.Contains(result.IncompleteReason, "model request budget exhausted") {
		t.Fatalf("incomplete=%v reason=%q, want incomplete with budget diagnostic", result.Incomplete, result.IncompleteReason)
	}
	if result.Trace == nil || len(result.Trace.Attempts) != 1 || !strings.Contains(result.Trace.Attempts[0].ValidationError, "missing coverage evidence") {
		t.Fatalf("trace = %#v, want one attempt preserving validation error", result.Trace)
	}
	if result.Value != "incomplete" {
		t.Fatalf("result.Value = %#v, want preserved parsed draft", result.Value)
	}
}
