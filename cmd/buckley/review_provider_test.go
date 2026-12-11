package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/tool"
)

func TestBuckbot_ProviderTokenCaps(t *testing.T) {
	newSrv := func(content string) (*httptest.Server, *atomic.Int32) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			var req struct {
				Model               string            `json:"model"`
				MaxTokens           *int              `json:"max_tokens"`
				MaxCompletionTokens *int              `json:"max_completion_tokens"`
				Tools               []json.RawMessage `json:"tools"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode: %v", err)
				http.Error(w, err.Error(), 400)
				return
			}
			posts.Add(1)
			if req.Model != "local-review" {
				t.Errorf("model=%q, want bare local-review", req.Model)
			}
			if req.MaxTokens == nil || *req.MaxTokens <= 0 || *req.MaxTokens > 512 {
				t.Errorf("max_tokens=%v, want 1..512", req.MaxTokens)
			}
			if req.MaxCompletionTokens != nil {
				t.Errorf("max_completion_tokens=%d, want absent", *req.MaxCompletionTokens)
			}
			if len(req.Tools) != 0 {
				t.Errorf("tools=%v, want none", req.Tools)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"chatcmpl-review","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`, req.Model, content)
		}))
		t.Cleanup(srv.Close)
		return srv, &posts
	}
	compatSrv, compatPosts := newSrv("openai-compatible-review")
	liteSrv, litePosts := newSrv("litellm-review")
	prov := func(url string) config.OpenAICompatibleConfig {
		return config.OpenAICompatibleConfig{Enabled: true, BaseURL: url, APIKey: "test-key", Models: []string{"local-review"}, ContextLengths: map[string]int{"local-review": 64000}, Pricing: map[string]config.ModelPricingOverride{"local-review": {}}}
	}
	cfg := &config.Config{Providers: config.ProviderConfig{OpenAICompatible: prov(compatSrv.URL), LiteLLM: config.LiteLLMConfig(prov(liteSrv.URL))}}
	cfg.Models.DefaultProvider = "openai_compatible"
	manager, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("model.NewManager: %v", err)
	}
	cases := []struct {
		providerID, modelID, want string
		posts                     *atomic.Int32
		other                     *atomic.Int32
	}{{"openai_compatible", "openai_compatible/local-review", "openai-compatible-review", compatPosts, litePosts}, {"litellm", "litellm/local-review", "litellm-review", litePosts, compatPosts}}
	for _, tc := range cases {
		t.Run(tc.providerID, func(t *testing.T) {
			policy, usd, err := withReviewTokenBudgets(automatedReviewOptions{}, manager, tc.modelID, config.TokenBudget{}, config.TokenBudget{Input: 40000, Output: 1024}, 0, false, io.Discard)
			if err != nil {
				t.Fatalf("withReviewTokenBudgets: %v", err)
			}
			if usd != 0 || policy.tokenBudget == nil {
				t.Fatalf("usd=%v tokenBudget=%v, want direct token metering", usd, policy.tokenBudget)
			}
			before, otherBefore := tc.posts.Load(), tc.other.Load()
			runner := oneshot.NewAgentRunner(oneshot.AgentRunnerConfig{Models: manager, Registry: tool.NewEmptyRegistry(), ModelID: tc.modelID})
			budget := agentloop.NewRequestBudget(1)
			result, err := runner.Run(context.Background(), "system", "task", nil, oneshot.AgentExecutionOpts{TokenBudget: policy.tokenBudget, RequestBudget: budget, MaxOutputTokens: 512, FixedOutputLimit: true})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result == nil || result.Response != tc.want {
				t.Fatalf("result=%+v, want response %q", result, tc.want)
			}
			if result.ProviderID != tc.providerID {
				t.Fatalf("ProviderID=%q, want %q", result.ProviderID, tc.providerID)
			}
			if budget.Remaining() != 0 {
				t.Fatalf("request budget remaining=%d, want consumed slot", budget.Remaining())
			}
			if n := tc.posts.Load(); n != before+1 {
				t.Fatalf("%s posts=%d, want %d", tc.providerID, n, before+1)
			}
			if n := tc.other.Load(); n != otherBefore {
				t.Fatalf("wrong endpoint posts=%d, want unchanged %d", n, otherBefore)
			}
		})
	}
}
