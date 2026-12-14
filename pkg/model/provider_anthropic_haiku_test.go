package model

import (
	"encoding/json"
	"math"
	"testing"
)

func TestAnthropicProvider_HaikuEffortAndDisabledThinking(t *testing.T) {
	disabled := false
	for _, reasoning := range []*ReasoningConfig{{Effort: "low"}, {Enabled: &disabled}, {Effort: "off"}} {
		req, err := (&AnthropicProvider{}).toAnthropicRequest(ChatRequest{Model: "anthropic/claude-haiku-5-5", Temperature: 0.7, MaxTokens: 2048, Reasoning: reasoning}, false)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(req)
		var wire map[string]any
		_ = json.Unmarshal(data, &wire)
		if _, ok := wire["temperature"]; ok {
			t.Fatal("Haiku rejects sampling parameters")
		}
		if reasoning.Effort == "low" && req.OutputConfig.Effort != "low" {
			t.Fatal("lost low-effort request")
		}
		if (reasoning.Enabled != nil || reasoning.Effort == "off") && (req.Thinking == nil || req.Thinking.Type != "disabled") {
			t.Fatalf("lost disabled-thinking request for %#v: got %#v", reasoning, req.Thinking)
		}
		if req.MaxTokens != 2048 {
			t.Fatal("lost output-token cap")
		}
	}
}

func TestManagerCalculateBoundedCost_HaikuPricesByPromptTier(t *testing.T) {
	id := "anthropic/claude-haiku-5-5"
	mgr := newCostBoundedTestManager("anthropic", ModelInfo{ID: id, Pricing: ModelPricing{Prompt: 0.1, Completion: 0.5}})
	tests := []struct {
		name  string
		usage Usage
		want  float64
	}{
		{"invoice at the 100K threshold", Usage{PromptTokens: 100000, CompletionTokens: 2000}, 0.011},
		{"invoice over the threshold", Usage{PromptTokens: 150000, CompletionTokens: 2000}, 0.08},
		// Every input token of an admission bound may be a 5-minute write.
		{"admission bound over the threshold", Usage{PromptTokens: 150000, CompletionTokens: 2000, AdmissionBound: true}, 0.15*0.625 + 0.005},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mgr.CalculateBoundedCost(id, tt.usage)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(got-tt.want) > 1e-12 {
				t.Fatalf("bounded cost = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTieredPricing_GPT6LongContext(t *testing.T) {
	sol := ModelPricing{Prompt: 2, Completion: 10, CacheRead: 0.1, CacheWrite: 2.5}
	if got := tieredPricing("openai/gpt-6.2-sol", "openai", sol, openAILongContextTokens); got != sol {
		t.Fatalf("at the threshold = %#v, want the standard price", got)
	}
	want := ModelPricing{Prompt: 4, Completion: 15, CacheRead: 0.2, CacheWrite: 5}
	for _, provider := range []string{"openai", "openrouter"} {
		if got := tieredPricing("openai/gpt-6.2-sol", provider, sol, openAILongContextTokens+1); got != want {
			t.Fatalf("%s over the threshold = %#v, want %#v", provider, got, want)
		}
	}
}

func TestTieredPricing_AnthropicKeepsExplicitRates(t *testing.T) {
	id := "anthropic/claude-haiku-5-5"
	catalog := ModelPricing{Prompt: 0.10, Completion: 0.60, CacheRead: 0.02, CacheWrite: 0.15, CacheWrite1h: 0.25}
	if got := tieredPricing(id, "anthropic", catalog, 100000); got != catalog {
		t.Fatalf("Anthropic pricing = %#v, want configured rates %#v", got, catalog)
	}
}

func TestAnthropicProvider_CacheUsageAndBoundedPricing(t *testing.T) {
	var response anthropicResponse
	if err := json.Unmarshal([]byte(`{"id":"cached","model":"claude-haiku-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":100,"cache_read_input_tokens":2000,"cache_creation_input_tokens":400,"cache_creation":{"ephemeral_1h_input_tokens":100},"output_tokens":50,"output_tokens_details":{"thinking_tokens":10}}}`), &response); err != nil {
		t.Fatal(err)
	}
	got, err := response.toChatResponse()
	if err != nil {
		t.Fatal(err)
	}
	u := got.Usage
	if u.PromptTokens != 2500 || u.TotalTokens != 2550 || u.PromptTokensDetails.CachedTokens != 2000 || u.CacheWriteTokens != 400 || u.CacheWrite1hTokens != 100 || u.CompletionTokenDetails.ReasoningTokens != 10 {
		t.Fatalf("lost cache/thinking accounting: %#v", u)
	}
	id := "anthropic/claude-haiku-5-5"
	mgr := newCostBoundedTestManager("anthropic", ModelInfo{ID: id, Pricing: ModelPricing{Prompt: 0.1, Completion: 0.5}})
	price, err := mgr.CalculateCost(id, u)
	if err != nil || math.Abs(price-0.0001125) > 1e-12 {
		t.Fatalf("cache cost = %.10f, %v", price, err)
	}
	bounded, err := mgr.CalculateBoundedCost(id, u)
	if err != nil || bounded < price {
		t.Fatalf("cache ceiling = %v, %v; billed estimate=%v", bounded, err, price)
	}
	req := ChatRequest{Model: id, MaxTokens: 2048, CacheControl: &CacheControl{Type: "ephemeral"}, Messages: []Message{{Role: "user", Content: "hello"}}}
	normalized, err := mgr.NormalizeCostBoundedRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := (&AnthropicProvider{}).toAnthropicRequest(normalized, false)
	if err != nil || wire.CacheControl == nil || wire.CacheControl.Type != "ephemeral" {
		t.Fatalf("cache control lost at native boundary: %#v, %v", wire, err)
	}
	u.CacheWrite1hTokens = 401
	if _, err := mgr.CalculateBoundedCost(id, u); err == nil {
		t.Fatal("admitted inconsistent cache usage")
	}
}
