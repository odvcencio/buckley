package agentloop

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/conversation"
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

func TestTokenBudget_FinalizeOnStop_HoldsBackSynthesisInput(t *testing.T) {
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
	synthFloor := boundOf(withLowReasoningEffort((&Controller{}).prepareFinalizationRequest(toolReq, "the review budget leaves one final synthesis request", nil)))
	inspBound := boundOf(toolReq)
	if inspBound <= 0 || synthFloor <= 0 {
		t.Fatalf("bounds synthesis=%d inspection=%d", synthFloor, inspBound)
	}
	tightInput := synthFloor + inspBound/2
	budget := NewTokenBudget(tightInput, 5000)
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: budget, FinalizeOnStop: true}}
	if _, _, err := ctrl.reserveRequestTokens(toolReq); err == nil || !strings.Contains(err.Error(), "reserved synthesis input") {
		t.Fatalf("tight inspection err = %v, want reserved synthesis input rejection", err)
	}
	if budget.shared.input != tightInput {
		t.Fatalf("rejected inspection debited input: got %d want %d", budget.shared.input, tightInput)
	}
	finReq := ctrl.prepareFinalizationRequest(toolReq, "the review budget leaves one final synthesis request", nil)
	if _, reserved, err := ctrl.reserveRequestTokens(finReq); err != nil {
		t.Fatalf("affordable finalization rejected: %v (reserved=%+v)", err, reserved)
	}
	ampleBudget := NewTokenBudget(synthFloor+inspBound+10000, 5000)
	ample := &Controller{cfg: ControllerConfig{TokenBudget: ampleBudget, FinalizeOnStop: true}}
	got, reserved, err := ample.reserveRequestTokens(toolReq)
	if err != nil {
		t.Fatalf("ample inspection rejected: %v", err)
	}
	if reserved.input <= 0 || reserved.input > synthFloor+inspBound+10000 || got.Tools == nil {
		t.Fatalf("ample reservation=%+v got=%+v", reserved, got)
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

func TestTokenBudget_AdmittedShardsShareFixedOutputAndReturnUnused(t *testing.T) {
	for _, admitted := range []int{1, 2, 8} {
		t.Run(fmt.Sprintf("admitted_%d", admitted), func(t *testing.T) {
			const totalOutput = 4096
			parent := NewTokenBudget(100000, totalOutput)
			wantShare := totalOutput / admitted
			wantInputSpent := 0
			wantOutputSpent := 0
			remainingWeight := float64(admitted)
			children := make([]*TokenBudget, admitted)
			for i := 0; i < admitted; i++ {
				child := parent.ReserveShare(1, remainingWeight)
				remainingWeight--
				if child.output != wantShare {
					t.Fatalf("shard %d output = %d, want %d", i+1, child.output, wantShare)
				}
				children[i] = child
			}
			for _, child := range children {
				ctrl := &Controller{cfg: ControllerConfig{TokenBudget: child}}
				_, reserved, err := ctrl.reserveRequestTokens(model.ChatRequest{Model: "openrouter/example:free", MaxTokens: wantShare})
				if err != nil {
					t.Fatal(err)
				}
				usage := model.Usage{PromptTokens: reserved.input, CompletionTokens: 1, TotalTokens: reserved.input + 1}
				if err := child.settle(reserved, usage); err != nil {
					t.Fatal(err)
				}
				wantInputSpent += usage.PromptTokens
				wantOutputSpent += usage.CompletionTokens
				child.ReturnUnusedTo(parent)
			}
			if parent.shared.input != 100000-wantInputSpent {
				t.Fatalf("shared input = %d, want %d", parent.shared.input, 100000-wantInputSpent)
			}
			if parent.output != totalOutput-wantOutputSpent {
				t.Fatalf("returned output = %d, want %d", parent.output, totalOutput-wantOutputSpent)
			}
		})
	}
}

func TestTokenBudget_ReserveShareOneOfEight(t *testing.T) {
	parent := NewTokenBudget(50_000, 32_768)
	child := parent.ReserveShare(1, 8)
	if child == nil || child.shared != parent.shared {
		t.Fatal("child must share the parent input balance")
	}
	if child.output != 4096 {
		t.Fatalf("child output = %d, want 4096", child.output)
	}
	if parent.output != 32_768-4096 {
		t.Fatalf("parent output = %d, want %d", parent.output, 32_768-4096)
	}
	zero := NewTokenBudget(1000, 0).ReserveShare(1, 1)
	if zero == nil || zero.output != 0 || zero.shared == nil {
		t.Fatalf("zero-output child = %+v, want real zero child sharing input", zero)
	}
	full := NewTokenBudget(1000, 500).ReserveShare(3, 3)
	if full.output != 500 {
		t.Fatalf("full-share child output = %d, want 500", full.output)
	}
	ceilParent := NewTokenBudget(1000, 10)
	if got := ceilParent.ReserveShare(1, 3); got.output != 4 {
		t.Fatalf("ceil child output = %d, want 4", got.output)
	}
}

func TestTokenBudget_ReserveShareEqualShardsTinyBalances(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tokenBalance int
		wantAdmitted int
	}{
		{name: "one token", tokenBalance: 1, wantAdmitted: 1},
		{name: "two tokens", tokenBalance: 2, wantAdmitted: 2},
		{name: "eight tokens", tokenBalance: 8, wantAdmitted: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := NewTokenBudget(4096, tc.tokenBalance)
			remainingWeight := 8.0
			admitted := 0
			total := 0
			for i := 0; i < 8; i++ {
				w := 1.0
				rem := remainingWeight
				remainingWeight -= w
				child := parent.ReserveShare(w, max(w, rem))
				if child.output > 0 {
					admitted++
				}
				total += child.output
			}
			if admitted != tc.wantAdmitted {
				t.Fatalf("admitted = %d, want %d", admitted, tc.wantAdmitted)
			}
			if total != tc.tokenBalance || parent.output != 0 {
				t.Fatalf("total = %d parent output = %d, want %d and 0", total, parent.output, tc.tokenBalance)
			}
		})
	}
}

func TestTokenBudget_ReserveShareUnequalAndReturnUnused(t *testing.T) {
	parent := NewTokenBudget(50_000, 9000)
	first := parent.ReserveShare(1, 3)
	second := parent.ReserveShare(2, 3)
	if first.output != 3000 || second.output != 4000 {
		t.Fatalf("children = %d, %d, want 3000, 4000", first.output, second.output)
	}
	if parent.output != 2000 {
		t.Fatalf("parent output = %d, want 2000", parent.output)
	}
	ctrl := &Controller{cfg: ControllerConfig{TokenBudget: second}}
	_, reserved, err := ctrl.reserveRequestTokens(model.ChatRequest{Model: "openrouter/example:free", MaxTokens: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if second.output != 3000 {
		t.Fatalf("second output after charge = %d, want 3000", second.output)
	}
	inputBefore := parent.shared.input
	second.ReturnUnusedTo(parent)
	if second.output != 0 || parent.output != 5000 {
		t.Fatalf("after return child=%d parent=%d, want 0, 5000", second.output, parent.output)
	}
	if parent.shared.input != inputBefore {
		t.Fatalf("return unused changed shared input: %d -> %d", inputBefore, parent.shared.input)
	}
	_ = reserved
	second.ReturnUnusedTo(parent)
	if parent.output != 5000 {
		t.Fatalf("second return double-counted: parent output = %d, want 5000", parent.output)
	}
	foreign := NewTokenBudget(1000, 100)
	first.ReturnUnusedTo(foreign)
	if first.output != 3000 || foreign.output != 100 {
		t.Fatalf("foreign return moved tokens: child=%d foreign=%d", first.output, foreign.output)
	}
	first.ReturnUnusedTo(nil)
	if first.output != 3000 {
		t.Fatalf("nil-parent return zeroed child: %d", first.output)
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

func TestRequestInputBound_ProjectionMatchesFullEstimate(t *testing.T) {
	req := costBoundTestRequests()["multi_message_history"]
	req.Messages = append(req.Messages,
		model.Message{Role: "tool", Content: strings.Repeat("<>&\u2028\u2029🌍\n\t\x00\"\\\xff", 1200), Name: "read_file", ToolCallID: "a"},
		model.Message{Role: "tool", Content: strings.Repeat("abc\b\r\f\x80", 480), ToolCallID: "b"},
		model.Message{Role: "tool", Content: []model.ContentPart{{Type: "text", Text: strings.Repeat("x", 10<<10)}}},
	)
	bound, err := measureRequestInput(req)
	if err != nil {
		t.Fatal(err)
	}
	source := req.Messages
	for limit := 8192; limit >= 1024; limit /= 2 {
		projected, changed := conversation.ProjectToolResultMessages(source, limit)
		if !changed {
			t.Fatalf("expected a projection at %d bytes", limit)
		}
		bound.applyToolProjection(req.Messages, projected)
		req.Messages = projected
		want, err := marshalBaselineConservativeBound(req)
		if err != nil {
			t.Fatal(err)
		}
		if got := bound.tokens(); got != want {
			t.Fatalf("bound at %d bytes = %d, want %d", limit, got, want)
		}
		if got, want := bound.messageBytes, model.EstimateMessagesBytes(projected); got != want {
			t.Fatalf("planning bytes at %d = %d, want %d", limit, got, want)
		}
	}
}
