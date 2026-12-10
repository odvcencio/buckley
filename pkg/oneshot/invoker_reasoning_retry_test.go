package oneshot

import (
	"context"
	"errors"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

type reasoningRetryClient struct {
	responses []retentionInvokerResponse
	requests  []model.ChatRequest
}

func (c *reasoningRetryClient) ChatCompletion(_ context.Context, req model.ChatRequest) (*model.ChatResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) > len(c.responses) {
		return nil, errors.New("unexpected model call")
	}
	next := c.responses[len(c.requests)-1]
	return next.resp, next.err
}

func TestDefaultInvoker_Invoke_ReasoningRetryGuards(t *testing.T) {
	disabled := &model.ReasoningConfig{Enabled: boolPtr(false)}
	for _, tc := range []struct {
		name          string
		effort        string
		profile       *model.ReasoningConfig
		wantCalls     int
		wantSecondEf  string
		wantSecondMax int
	}{
		{name: "nil reasoning skips retry", wantCalls: 1},
		{name: "none effort skips retry", effort: "none", wantCalls: 1},
		{name: "already low skips retry", effort: "low", wantCalls: 1},
		{name: "explicitly disabled skips retry", profile: disabled, wantCalls: 1},
		{name: "high retries at low", effort: "high", wantCalls: 2, wantSecondEf: "low"},
		{name: "high with max tokens retries clearing cap", profile: &model.ReasoningConfig{Effort: "high", MaxTokens: 1234}, wantCalls: 2, wantSecondEf: "low"},
		{name: "max tokens only retries clearing cap", profile: &model.ReasoningConfig{MaxTokens: 4321}, wantCalls: 2},
		{name: "low with max tokens retries clearing cap", profile: &model.ReasoningConfig{Effort: "low", MaxTokens: 777}, wantCalls: 2, wantSecondEf: "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := retentionChatResponse("first", &model.ExecutionIdentity{ResponseID: "first"}, model.Message{Role: "assistant", Content: "first draft", Reasoning: "draft notes"}, "length", 100, 20)
			second := retentionChatResponse("second", &model.ExecutionIdentity{ResponseID: "second"}, model.Message{Role: "assistant", Content: "second draft"}, "stop", 100, 10)
			client := &reasoningRetryClient{responses: []retentionInvokerResponse{{resp: first}, {resp: second}}}
			cfg := InvokerConfig{Client: client, Model: "test-model", Provider: "openai", ReasoningEffort: tc.effort}
			if tc.profile != nil {
				cfg.RequestProfile = RequestProfile{Reasoning: tc.profile}
			}
			invoker := NewInvoker(cfg)

			result, trace, err := invoker.Invoke(t.Context(), "system", "user", retentionToolDef(), nil)
			if len(client.requests) != tc.wantCalls {
				t.Fatalf("model calls = %d, want %d", len(client.requests), tc.wantCalls)
			}
			if result == nil || trace == nil {
				t.Fatalf("result/trace = %#v/%#v, want non-nil", result, trace)
			}
			if tc.wantCalls == 1 {
				if err == nil {
					t.Fatal("Invoke error = nil, want truncated first response error")
				}
				if result.TextContent != "first draft" || len(trace.Attempts) != 0 {
					t.Fatalf("result = %+v attempts = %d, want first draft single attempt", result, len(trace.Attempts))
				}
				return
			}
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			if result.TextContent != "second draft" || trace.Content != "second draft" {
				t.Fatalf("result/trace content = %q/%q, want second draft", result.TextContent, trace.Content)
			}
			if result.Trace != trace || len(trace.Attempts) != 2 || trace.Tokens.Input != 200 || trace.Tokens.Output != 30 {
				t.Fatalf("trace = %#v, want 2-attempt aggregate 200/30", trace)
			}
			retryReq := client.requests[1]
			if retryReq.Reasoning == nil {
				t.Fatal("retry request reasoning = nil, want low-effort candidate")
			}
			if retryReq.Reasoning.Effort != tc.wantSecondEf || retryReq.Reasoning.MaxTokens != tc.wantSecondMax {
				t.Fatalf("retry reasoning = %+v, want effort %q maxTokens %d", retryReq.Reasoning, tc.wantSecondEf, tc.wantSecondMax)
			}
			if tc.profile != nil && tc.profile.MaxTokens > 0 && client.requests[0].Reasoning.MaxTokens != tc.profile.MaxTokens {
				t.Fatalf("first request reasoning mutated: %+v", client.requests[0].Reasoning)
			}
		})
	}

	t.Run("retry partial error aggregates both attempts without panic", func(t *testing.T) {
		transportErr := errors.New("transport dropped after body")
		first := retentionChatResponse("first", &model.ExecutionIdentity{ResponseID: "first"}, model.Message{Role: "assistant", Content: "first draft", Reasoning: "draft notes"}, "length", 100, 20)
		second := retentionChatResponse("second", &model.ExecutionIdentity{ResponseID: "second"}, model.Message{Role: "assistant", Content: "second draft"}, "stop", 100, 10)
		client := &reasoningRetryClient{responses: []retentionInvokerResponse{{resp: first}, {resp: second, err: transportErr}}}
		invoker := NewInvoker(InvokerConfig{Client: client, Model: "test-model", Provider: "openai", ReasoningEffort: "high"})

		result, trace, err := invoker.Invoke(t.Context(), "system", "user", retentionToolDef(), nil)
		if !errors.Is(err, transportErr) {
			t.Fatalf("Invoke error = %v, want joined transport error", err)
		}
		if len(client.requests) != 2 {
			t.Fatalf("model calls = %d, want 2", len(client.requests))
		}
		// First draft has content, so the existing preference keeps it over a
		// failed retry; both attempts still aggregate into the returned trace.
		if result == nil || result.TextContent != "first draft" {
			t.Fatalf("result = %#v, want retained first draft", result)
		}
		if result.Trace != trace || trace == nil || len(trace.Attempts) != 2 || trace.Attempts[1].Trace.Content != "second draft" {
			t.Fatalf("trace = %#v, want 2-attempt aggregate with retry draft", trace)
		}
		if trace.Tokens.Input != 200 || trace.Tokens.Output != 30 || len(trace.ModelExecutions) != 2 {
			t.Fatalf("aggregate usage/identities = %+v/%+v, want both attempts counted once", trace.Tokens, trace.ModelExecutions)
		}
	})

	t.Run("candidate comparison guards", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			reasoning  *model.ReasoningConfig
			wantRetry  bool
			wantEffort string
		}{
			{name: "nil", wantRetry: false},
			{name: "none", reasoning: &model.ReasoningConfig{Effort: "none"}, wantRetry: false, wantEffort: "none"},
			{name: "off", reasoning: &model.ReasoningConfig{Effort: "off"}, wantRetry: false, wantEffort: "off"},
			{name: "low", reasoning: &model.ReasoningConfig{Effort: "low"}, wantRetry: false, wantEffort: "low"},
			{name: "minimal", reasoning: &model.ReasoningConfig{Effort: "minimal"}, wantRetry: false, wantEffort: "minimal"},
			{name: "disabled high", reasoning: &model.ReasoningConfig{Effort: "high", MaxTokens: 99, Enabled: boolPtr(false)}, wantRetry: false, wantEffort: "high"},
			{name: "medium", reasoning: &model.ReasoningConfig{Effort: "medium", MaxTokens: 99}, wantRetry: true, wantEffort: "low"},
			{name: "empty with cap", reasoning: &model.ReasoningConfig{MaxTokens: 99}, wantRetry: true},
		} {
			req := model.ChatRequest{Reasoning: tc.reasoning}
			if got := withLowEffort(req).Reasoning != req.Reasoning; got != tc.wantRetry {
				t.Errorf("%s: request changed = %v, want %v", tc.name, got, tc.wantRetry)
			}
			candidate := withLowEffort(req)
			if tc.reasoning == nil {
				if candidate.Reasoning != nil {
					t.Errorf("%s: candidate reasoning = %+v, want nil", tc.name, candidate.Reasoning)
				}
				continue
			}
			if candidate.Reasoning.Effort != tc.wantEffort {
				t.Errorf("%s: candidate effort = %q, want %q", tc.name, candidate.Reasoning.Effort, tc.wantEffort)
			}
			if tc.wantRetry && candidate.Reasoning.MaxTokens != 0 {
				t.Errorf("%s: candidate MaxTokens = %d, want cleared", tc.name, candidate.Reasoning.MaxTokens)
			}
			if !tc.wantRetry && candidate.Reasoning.MaxTokens != tc.reasoning.MaxTokens {
				t.Errorf("%s: unchanged candidate MaxTokens = %d, want %d", tc.name, candidate.Reasoning.MaxTokens, tc.reasoning.MaxTokens)
			}
			if tc.reasoning.Enabled != nil && (candidate.Reasoning.Enabled == nil || *candidate.Reasoning.Enabled) {
				t.Errorf("%s: candidate re-enabled disabled reasoning: %+v", tc.name, candidate.Reasoning)
			}
		}
	})
}
