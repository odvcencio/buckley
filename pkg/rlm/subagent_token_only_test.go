package rlm

import (
	"context"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/tool"
)

type tokenOnlySubAgentModelClient struct {
	scriptedSubAgentModelClient
	normalizeCalls int
	lastMaxTokens  int
}

func (c *tokenOnlySubAgentModelClient) NormalizeTokenBoundedRequest(req model.ChatRequest) (model.ChatRequest, error) {
	c.normalizeCalls++
	if req.MaxTokens <= 0 || req.MaxTokens > 512 {
		req.MaxTokens = 512
	}
	c.lastMaxTokens = req.MaxTokens
	return req, nil
}

func newTokenOnlySubAgent(t *testing.T, fake *tokenOnlySubAgentModelClient, maxCostUSD float64) *SubAgent {
	t.Helper()
	agent, err := NewSubAgent(SubAgentConfig{
		ID:            "token-only-agent",
		Model:         "fake/model",
		MaxIterations: 3,
		MaxCostUSD:    maxCostUSD,
		TokenBudget:   agentloop.NewTokenBudget(8192, 512),
	}, SubAgentDeps{Models: &model.Manager{}, Registry: tool.NewEmptyRegistry()})
	if err != nil {
		t.Fatalf("NewSubAgent: %v", err)
	}
	agent.client = fake
	return agent
}

func TestSubAgentExecute_TokenOnlyNormalizerAccepted(t *testing.T) {
	fake := &tokenOnlySubAgentModelClient{scriptedSubAgentModelClient: scriptedSubAgentModelClient{steps: []scriptedSubAgentModelStep{
		{resp: &model.ChatResponse{Choices: []model.Choice{{Message: model.Message{Role: "assistant", Content: "token-only summary"}, FinishReason: "stop"}}}},
	}}}
	agent := newTokenOnlySubAgent(t, fake, 0)

	result, err := agent.Execute(context.Background(), "summarize with token budget")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if fake.calls != 1 {
		t.Fatalf("model calls = %d, want 1", fake.calls)
	}
	if strings.TrimSpace(result.Summary) == "" {
		t.Fatal("Summary is empty")
	}
	if fake.normalizeCalls == 0 {
		t.Fatal("NormalizeTokenBoundedRequest was not called")
	}
	if fake.lastMaxTokens <= 0 || fake.lastMaxTokens > 512 {
		t.Fatalf("normalized MaxTokens = %d, want limited allowance in (0,512]", fake.lastMaxTokens)
	}
}

func TestSubAgentExecute_TokenOnlyNormalizerRejectedForMixedCaps(t *testing.T) {
	fake := &tokenOnlySubAgentModelClient{scriptedSubAgentModelClient: scriptedSubAgentModelClient{steps: []scriptedSubAgentModelStep{
		{resp: &model.ChatResponse{Choices: []model.Choice{{Message: model.Message{Role: "assistant", Content: "must not dispatch"}, FinishReason: "stop"}}}},
	}}}
	agent := newTokenOnlySubAgent(t, fake, 0.01)

	_, err := agent.Execute(context.Background(), "summarize with mixed caps")
	if err == nil {
		t.Fatal("Execute succeeded, want rejection for missing cost normalizer")
	}
	if fake.calls != 0 {
		t.Fatalf("model calls = %d, want 0 dispatch before rejection", fake.calls)
	}
}
