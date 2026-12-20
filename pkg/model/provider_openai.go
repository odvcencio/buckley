package model

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const openAIBaseURL = "https://api.openai.com/v1"

// OpenAIProvider provides completions via OpenAI's native API.
type OpenAIProvider struct {
	apiKey     string
	baseURL    string
	httpClientMu sync.RWMutex
	httpClient   *http.Client
	transport  *ProviderTransport
	overrides  catalogOverrides
}

// openAIModels is the curated native catalog: the current GPT-6 lineup,
// flagship first. Older OpenAI models stay usable as forward-compatible IDs
// (see GetModelInfo) or as configured models with prices.
//
// Prices are the Standard tier for prompts up to 272K tokens, per million
// tokens, from developers.openai.com/api/docs/pricing (20 Nov 2026).
// CacheWrite is the 30-minute write price; Buckley does not request the
// 12-hour lifetime.
var openAIModels = []ModelInfo{
	{
		ID:                  "openai/gpt-6.2-astra",
		Name:                "GPT-6.2 Astra",
		ContextLength:       1050000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 8.0, Completion: 40.0, CacheRead: 0.4, CacheWrite: 10.0},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "parallel_tool_calls", "reasoning", "structured_output"},
	},
	{
		ID:                  "openai/gpt-6.2-sol",
		Name:                "GPT-6.2 Sol",
		ContextLength:       1050000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 2.0, Completion: 10.0, CacheRead: 0.1, CacheWrite: 2.5},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "parallel_tool_calls", "reasoning", "structured_output"},
	},
	{
		ID:                  "openai/gpt-6.1-terra",
		Name:                "GPT-6.1 Terra",
		ContextLength:       1050000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 1.0, Completion: 5.0, CacheRead: 0.05, CacheWrite: 1.25},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "parallel_tool_calls", "reasoning", "structured_output"},
	},
	{
		ID:                  "openai/gpt-6-luna",
		Name:                "GPT-6 Luna",
		ContextLength:       1050000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 0.1, Completion: 0.5, CacheRead: 0.01, CacheWrite: 0.125},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "parallel_tool_calls", "reasoning", "structured_output"},
	},
}

// openAIModelIndex for quick lookup
var openAIModelIndex map[string]ModelInfo

func init() {
	// Each GPT-6 model is also listed in pro mode: the same model and
	// per-token price, sent with reasoning.mode "pro" on the Responses API.
	for _, m := range append([]ModelInfo(nil), openAIModels...) {
		if openAIModelMajor(m.ID) >= 6 {
			pro := m
			pro.ID += "-pro"
			pro.Name += " Pro"
			openAIModels = append(openAIModels, pro)
		}
	}
	openAIModelIndex = make(map[string]ModelInfo, len(openAIModels))
	for _, m := range openAIModels {
		openAIModelIndex[m.ID] = m
	}
}

// openAIProModel splits a pro-mode model name, such as gpt-6.1-terra-pro,
// into the model OpenAI serves (gpt-6.1-terra) and true. OpenAI has no
// separate GPT-6 pro models: pro is reasoning.mode "pro" on the base model.
func openAIProModel(model string) (string, bool) {
	base, ok := strings.CutSuffix(strings.TrimSpace(model), "-pro")
	if !ok || openAIModelMajor(base) < 6 {
		return model, false
	}
	return base, true
}

// NewOpenAIProvider builds a provider using the supplied API key.
func NewOpenAIProvider(apiKey, baseURL string, networkLogsEnabled bool) *OpenAIProvider {
	if baseURL == "" {
		baseURL = openAIBaseURL
	}
	transport := NewLoggingTransportWithEnabled(nil, networkLogsEnabled)
	return &OpenAIProvider{
		apiKey:  apiKey,
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   defaultTimeout,
			Transport: transport,
		},
		transport: NewProviderTransport(ProviderTransportOptions{}),
	}
}

// ID returns provider identifier.
func (p *OpenAIProvider) ID() string {
	return "openai"
}

// catalog is the configured overrides, named for this provider even when the
// provider was built without a config.
func (p *OpenAIProvider) catalog() catalogOverrides {
	o := p.overrides
	o.prefix = "openai/"
	return o
}

// FetchCatalog returns the curated catalog.
func (p *OpenAIProvider) FetchCatalog() (*ModelCatalog, error) {
	return &ModelCatalog{Data: p.catalog().apply(openAIModels)}, nil
}

// GetModelInfo returns static metadata for a given model.
func (p *OpenAIProvider) GetModelInfo(modelID string) (*ModelInfo, error) {
	if strings.TrimSpace(modelID) == "" {
		return nil, fmt.Errorf("openai model not found: %s", modelID)
	}
	if info, ok := p.catalog().lookup(openAIModels, openAIModelIndex, modelID); ok && (strings.HasPrefix(modelID, "openai/") || !strings.Contains(modelID, "/")) {
		return &info, nil
	}
	// Forward-compatible fallback: unknown IDs stay usable with minimal
	// metadata, and with a configured price when there is one.
	info := p.catalog().withPrice(ModelInfo{ID: modelID, Name: modelID})
	return &info, nil
}

// ChatCompletion executes a completion request via OpenAI.
func (p *OpenAIProvider) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	req.Stream = false
	// stream_options is a streaming-only OpenAI field. Cost-bounded request
	// normalization includes it in the conservative admission envelope, but
	// ordinary non-streaming dispatch must not put it on the wire.
	req.StreamOptions = nil
	if openAIUsesResponses(req) {
		return p.chatCompletionViaResponses(ctx, req)
	}
	return p.invoke(ctx, req)
}

// ChatCompletionStream streams responses from OpenAI.
func (p *OpenAIProvider) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	req.Stream = true
	chunkChan := make(chan StreamChunk, 10)
	errChan := make(chan error, 1)

	go func() {
		defer close(chunkChan)
		defer close(errChan)
		if openAIUsesResponses(req) {
			if err := p.streamResponses(ctx, req, chunkChan); err != nil {
				errChan <- err
			}
			return
		}
		if err := p.invokeStream(ctx, req, chunkChan); err != nil {
			errChan <- err
		}
	}()

	return chunkChan, errChan
}

// SetTimeout updates the OpenAI client timeout (0 disables timeout).
func (p *OpenAIProvider) SetTimeout(timeout time.Duration) {
	p.httpClientMu.Lock()
	defer p.httpClientMu.Unlock()
	if p.httpClient != nil {
		p.httpClient = &http.Client{
			Transport:     p.httpClient.Transport,
			CheckRedirect: p.httpClient.CheckRedirect,
			Jar:           p.httpClient.Jar,
			Timeout:       timeout,
		}
	}
}

func (p *OpenAIProvider) client() *http.Client {
	p.httpClientMu.RLock()
	defer p.httpClientMu.RUnlock()
	return p.httpClient
}

// SetRateLimit updates the OpenAI transport rate limit (QPS) and burst size.
func (p *OpenAIProvider) SetRateLimit(qps float64, burst int) {
	if p.transport != nil {
		p.transport.SetRateLimit(qps, burst)
	}
}

func (p *OpenAIProvider) setAuthHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
}

// openAIChatLimits moves an output limit set as max_tokens to
// max_completion_tokens. OpenAI's Chat Completions API deprecated max_tokens,
// and its reasoning models reject it ("Unsupported parameter: 'max_tokens'");
// every current chat model accepts max_completion_tokens.
func openAIChatLimits(req ChatRequest) ChatRequest {
	if req.MaxTokens > 0 {
		if req.MaxCompletionTokens <= 0 {
			req.MaxCompletionTokens = req.MaxTokens
		}
		req.MaxTokens = 0
	}
	return req
}

// openAIChatRequest is a Chat Completions request body. OpenAI rejects
// fields it does not know with HTTP 400 ("Unknown parameter"), so it carries
// only the OpenAI fields of a ChatRequest.
type openAIChatRequest struct {
	ChatRequest
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// openAIChatPayload drops the OpenRouter extensions a ChatRequest can carry
// (session_id, trace, transforms, models, provider, usage,
// include_reasoning and top-level cache_control) and sends reasoning as
// reasoning_effort, the Chat Completions field, on reasoning models only. A
// request to turn reasoning off sends no effort, because the accepted lowest
// value differs by model (GPT-6.2 rejects "none").
func openAIChatPayload(req ChatRequest) openAIChatRequest {
	req = openAIChatLimits(req)
	req.SessionID = ""
	req.Trace = nil
	req.Transforms = nil
	req.Models = nil
	req.Provider = nil
	req.Usage = nil
	req.IncludeReasoning = nil
	req.CacheControl = nil
	if len(req.Tools) == 0 {
		req.ToolChoice = ""
		req.ParallelToolCalls = nil
	}
	req.Messages = withoutReasoning(req.Messages)
	payload := openAIChatRequest{}
	if req.Reasoning != nil && openAIReasoningModel(req.Model) && (req.Reasoning.Enabled == nil || *req.Reasoning.Enabled) {
		effort := strings.ToLower(strings.TrimSpace(req.Reasoning.Effort))
		if effort != "" && effort != "none" && effort != "off" {
			payload.ReasoningEffort = effort
		}
	}

	req.Reasoning = nil
	payload.ChatRequest = req
	return payload
}

func (p *OpenAIProvider) invoke(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	data, err := p.transport.Do(ctx, p.client(), "POST", p.baseURL+"/chat/completions", openAIChatPayload(req), p.setAuthHeaders)
	if err != nil {
		return nil, err
	}

	var chatResp ChatResponse
	if err := json.Unmarshal(data, &chatResp); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	chatResp.AttemptEvidence = nil
	chatResp.ExecutionIdentity = observedExecutionIdentity(chatResp.ID, chatResp.Model, nil)

	return &chatResp, nil
}

func (p *OpenAIProvider) invokeStream(ctx context.Context, req ChatRequest, chunkChan chan<- StreamChunk) error {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	// Without include_usage the stream reports no tokens, so cost and cache
	// accounting would be blind.
	req.StreamOptions = &StreamOptions{IncludeUsage: true}
	return p.transport.Stream(ctx, p.client(), "POST", p.baseURL+"/chat/completions", openAIChatPayload(req), p.setAuthHeaders, chunkChan)
}

// openAIReasoningModel reports whether an OpenAI model takes
// reasoning_effort: the o-series and GPT-5 and later.
func openAIReasoningModel(model string) bool {
	name := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(model), "openai/"))
	if len(name) >= 2 && name[0] == 'o' && name[1] >= '1' && name[1] <= '9' {
		return true
	}
	return openAIModelMajor(model) >= 5
}

// openAIModelMajor returns the major version of a gpt- model, or 0.
func openAIModelMajor(model string) int {
	name := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(model), "openai/"))
	version, ok := strings.CutPrefix(name, "gpt-")
	if !ok {
		return 0
	}
	major := 0
	for _, r := range version {
		if r < '0' || r > '9' {
			break
		}
		major = major*10 + int(r-'0')
	}
	return major
}

// withoutReasoning drops the reasoning fields Chat Completions does not
// accept on input messages, copying only when one is set.
func withoutReasoning(messages []Message) []Message {
	var out []Message
	for i, msg := range messages {
		if msg.Reasoning == "" && len(msg.ReasoningDetails) == 0 {
			continue
		}
		if out == nil {
			out = append([]Message(nil), messages...)
		}
		out[i].Reasoning = ""
		out[i].ReasoningDetails = nil
	}
	if out == nil {
		return messages
	}
	return out
}
