package agentloop

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestTokenBudget_SharesAllowanceAndSettlesUsage(t *testing.T) {
	budget := NewTokenBudget(50_000, 100)
	first := &Controller{cfg: ControllerConfig{TokenBudget: budget}}
	second := &Controller{cfg: ControllerConfig{TokenBudget: budget}}
	req := model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 80}
	got, reserved, err := first.reserveRequestTokens(req)
	if err != nil || got.MaxTokens != 80 || got.RetryMode != model.RequestRetryAccounted {
		t.Fatalf("first request = %+v, reservation = %+v, error = %v", got, reserved, err)
	}
	_, pending, err := second.reserveRequestTokens(req)
	if err != nil || pending.output != 20 {
		t.Fatalf("parallel reservation = %+v, error = %v, want 20 output tokens", pending, err)
	}
	if err := budget.settle(reserved, model.Usage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150}); err != nil {
		t.Fatal(err)
	}
	// Usage omitted by the second call keeps its 20 tokens charged.
	if err := budget.settle(pending, model.Usage{}); err != nil {
		t.Fatal(err)
	}
	got, _, err = first.reserveRequestTokens(req)
	if err != nil || got.MaxTokens != 30 {
		t.Fatalf("next request = %+v, error = %v, want 30 output tokens", got, err)
	}
	if _, _, err := second.reserveRequestTokens(req); err == nil {
		t.Fatal("exhausted output allowance admitted another call")
	}
}

func TestTokenBudget_RejectsInputBeforeDispatch(t *testing.T) {
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: NewTokenBudget(100, 500)}}
	_, _, err := ctrl.reserveRequestTokens(model.ChatRequest{Messages: []model.Message{{Role: "user", Content: strings.Repeat("text", 100)}}})
	if err == nil || !strings.Contains(err.Error(), "100 remain") {
		t.Fatalf("error = %v, want input budget rejection", err)
	}
}

func TestTokenBudget_FitsToolProjectionWithoutChangingHistory(t *testing.T) {
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: NewTokenBudget(6_000, 500)}}
	toolText := "start " + strings.Repeat("result ", 3000) + " end"
	signature := "signed"
	req := model.ChatRequest{Messages: []model.Message{
		{Role: "user", Content: "Review this diff"},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "inspection"}}, ReasoningDetails: []model.ReasoningDetail{{Signature: &signature}}},
		{Role: "tool", ToolCallID: "inspection", Content: toolText},
	}}
	got, reserved, err := ctrl.reserveRequestTokens(req)
	if err != nil || reserved.input > 6000 {
		t.Fatalf("reservation = %+v, error = %v, want a bounded request", reserved, err)
	}
	content, _ := got.Messages[2].Content.(string)
	if !strings.HasPrefix(content, "start ") || !strings.HasSuffix(content, " end") || strings.Count(content, "tool result compacted") != 1 {
		t.Fatalf("projected result = %.100q, want head, tail, and one truncation marker", content)
	}
	if req.Messages[2].Content != toolText || got.Messages[0].Content != req.Messages[0].Content ||
		got.Messages[2].ToolCallID != "inspection" || got.Messages[1].ReasoningDetails[0].Signature != &signature {
		t.Fatal("budget projection changed the source result, review prompt, tool identity, or reasoning signature")
	}
}

func TestTokenBudget_DoesNotChargeRateLimitRejection(t *testing.T) {
	withoutTransportBackoff(t)
	requests := 0
	ctrl, err := NewController(ControllerConfig{
		TokenBudget: NewTokenBudget(5_000, 100),
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return model.ChatRequest{Model: "example:free", MaxTokens: 100}, nil
		},
		CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
			requests++
			if requests == 1 {
				return nil, &model.APIError{StatusCode: http.StatusTooManyRequests, LimitSource: model.SharedPoolLimitSource}
			}
			return textResponse("Done", model.Usage{PromptTokens: 100, CompletionTokens: 2, TotalTokens: 102}), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ctrl.Run(t.Context())
	if err != nil || requests != 2 || result.Message.Content != "Done" {
		t.Fatalf("result = %#v, requests = %d, error = %v, want success after one rejection", result, requests, err)
	}
}

func TestTokenBudget_SplitOutputPartitionsOutputAndSharesInput(t *testing.T) {
	parent := NewTokenBudget(10000, 1000)
	children := parent.SplitOutput(2)
	if len(children) != 2 {
		t.Fatalf("children = %d, want 2", len(children))
	}
	first := &Controller{cfg: ControllerConfig{TokenBudget: children[0]}}
	second := &Controller{cfg: ControllerConfig{TokenBudget: children[1]}}
	req := model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 400}
	got, reserved, err := first.reserveRequestTokens(req)
	if err != nil || got.MaxTokens != 400 {
		t.Fatalf("first child request = %+v, error = %v, want 400 output tokens", got, err)
	}
	got, _, err = second.reserveRequestTokens(req)
	if err != nil || got.MaxTokens != 400 {
		t.Fatalf("second child request = %+v, error = %v, want its own 400 output tokens", got, err)
	}
	if _, _, err := (&Controller{cfg: ControllerConfig{TokenBudget: parent}}).reserveRequestTokens(req); err == nil {
		t.Fatal("parent admitted a request after SplitOutput removed its output")
	}
	if err := children[0].settle(reserved, model.Usage{PromptTokens: 10, CompletionTokens: 100, TotalTokens: 110}); err != nil {
		t.Fatal(err)
	}
	got, _, err = first.reserveRequestTokens(model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 500})
	if err != nil || got.MaxTokens != 400 {
		t.Fatalf("settled first child request = %+v, error = %v, want refunded 400 output tokens", got, err)
	}
	got, _, err = second.reserveRequestTokens(model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 500})
	if err != nil || got.MaxTokens != 100 {
		t.Fatalf("second child request = %+v, error = %v, want only its unspent 100 output tokens", got, err)
	}
	// Fresh siblings share only the input budget; output headroom must not
	// mask a shared-input rejection. The request has a ~450-byte payload
	// plus 288 framing tokens, so only one send fits the 1000-token budget.
	inputParent := NewTokenBudget(1000, 1000)
	inputChildren := inputParent.SplitOutput(2)
	inputReq := model.ChatRequest{Messages: []model.Message{{Role: "user", Content: strings.Repeat("test", 100)}}}
	if _, _, err := (&Controller{cfg: ControllerConfig{TokenBudget: inputChildren[0]}}).reserveRequestTokens(inputReq); err != nil {
		t.Fatalf("first sibling request error = %v, want admitted", err)
	}
	if _, _, err := (&Controller{cfg: ControllerConfig{TokenBudget: inputChildren[1]}}).reserveRequestTokens(inputReq); err == nil || !strings.Contains(err.Error(), "input tokens") {
		t.Fatalf("second sibling request error = %v, want shared input tokens rejection", err)
	}
}

func TestTokenBudget_SplitOutputCreatesTrueZeroChild(t *testing.T) {
	children := NewTokenBudget(1000, 1).SplitOutput(2)
	if len(children) != 2 || children[1].output != 0 {
		t.Fatalf("children = %+v, want a true zero-capacity second child", children)
	}
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: children[1]}}
	if _, _, err := ctrl.reserveRequestTokens(model.ChatRequest{MaxTokens: 10}); err == nil {
		t.Fatal("zero-capacity child admitted a request")
	}
}

func TestTokenBudget_ToolRequestHoldsSynthesisReserve(t *testing.T) {
	budget := NewTokenBudget(50_000, 5000)
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: budget}}
	toolReq := testToolRequest(model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 4096}, "inspect")
	if budget.ShouldSynthesize(4096) {
		t.Fatal("ShouldSynthesize = true with 5000 output tokens and a 4096 request, want false")
	}
	got, _, err := ctrl.reserveRequestTokens(toolReq)
	if err != nil || got.MaxTokens != 2952 {
		t.Fatalf("tool request = %+v, error = %v, want output capped at remaining minus 2048-token reserve", got, err)
	}
}

func TestTokenBudget_ShouldSynthesizeAndToolsDisabledRequestUsesRemainder(t *testing.T) {
	budget := NewTokenBudget(50_000, 2000)
	if !budget.ShouldSynthesize(2048) {
		t.Fatal("ShouldSynthesize = false with 2000 output tokens, want true")
	}
	var nilBudget *TokenBudget
	if nilBudget.ShouldSynthesize(2048) {
		t.Fatal("nil TokenBudget.ShouldSynthesize = true, want false")
	}
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: budget}}
	req := model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 2048}
	got, _, err := ctrl.reserveRequestTokens(req)
	if err != nil || got.MaxTokens != 2000 {
		t.Fatalf("tools-disabled request = %+v, error = %v, want the full remaining shard allowance", got, err)
	}
}

func TestTokenBudget_TinyShardSynthesizesInsteadOfInspecting(t *testing.T) {
	children := NewTokenBudget(50_000, 100).SplitOutput(2)
	if !children[0].ShouldSynthesize(80) {
		t.Fatal("tiny shard ShouldSynthesize = false, want true")
	}
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: children[0]}}
	req := model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 80}
	got, _, err := ctrl.reserveRequestTokens(req)
	if err != nil || got.MaxTokens != 50 {
		t.Fatalf("tiny tools-disabled request = %+v, error = %v, want its clamped 50 output tokens", got, err)
	}
}

func TestRequestBudget_SharedAcrossControllers(t *testing.T) {
	withoutTransportBackoff(t)
	budget := NewRequestBudget(3)

	denied, err := NewController(ControllerConfig{
		TokenBudget:   NewTokenBudget(100, 500),
		RequestBudget: budget,
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return model.ChatRequest{Model: "example:free", Messages: []model.Message{{Role: "user", Content: strings.Repeat("text", 100)}}}, nil
		},
		CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
			t.Fatal("provider invoked after token-budget denial")
			return nil, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := denied.Run(t.Context()); err == nil {
		t.Fatal("token-budget-denied controller ran successfully")
	}
	if got := budget.Remaining(); got != 3 {
		t.Fatalf("remaining slots after token denial = %d, want 3", got)
	}

	calls := 0
	newController := func(call func() (*model.ChatResponse, error)) *Controller {
		ctrl, err := NewController(ControllerConfig{
			RequestBudget: budget,
			BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
				return model.ChatRequest{Model: "example:free", MaxTokens: 100}, nil
			},
			CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
				calls++
				return call()
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		return ctrl
	}

	first := newController(func() (*model.ChatResponse, error) {
		if calls == 1 {
			return nil, &model.APIError{StatusCode: http.StatusTooManyRequests, LimitSource: model.SharedPoolLimitSource}
		}
		return textResponse("Done", model.Usage{PromptTokens: 100, CompletionTokens: 2, TotalTokens: 102}), nil
	})
	if result, err := first.Run(t.Context()); err != nil || result.Message.Content != "Done" {
		t.Fatalf("first result = %#v, error = %v", result, err)
	}
	second := newController(func() (*model.ChatResponse, error) {
		return textResponse("Done", model.Usage{PromptTokens: 100, CompletionTokens: 2, TotalTokens: 102}), nil
	})
	if result, err := second.Run(t.Context()); err != nil || result.Message.Content != "Done" {
		t.Fatalf("second result = %#v, error = %v", result, err)
	}
	if calls != 3 {
		t.Fatalf("provider calls = %d, want 3 (one 429 and two successes)", calls)
	}

	third := newController(func() (*model.ChatResponse, error) {
		return textResponse("Done", model.Usage{PromptTokens: 100, CompletionTokens: 2, TotalTokens: 102}), nil
	})
	result, err := third.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "review model request budget exhausted") {
		t.Fatalf("third result = %#v, error = %v, want request-budget stop", result, err)
	}
	if calls != 3 {
		t.Fatalf("provider calls after denial = %d, want 3", calls)
	}
}
