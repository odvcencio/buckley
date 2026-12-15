package model

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ollamaBaseURL           = "http://localhost:11434"
	ollamaDefaultContextLen = 8192
	ollamaTagsCacheTTL      = 30 * time.Second
	ollamaShowCacheTTL      = 5 * time.Minute
)

type ollamaShowMetadata struct {
	contextLength int
	vision        bool
	fetchedAt     time.Time
}

// OllamaProvider implements Provider for local Ollama instances.
type OllamaProvider struct {
	baseURL    string
	httpClient *http.Client
	transport  *ProviderTransport

	cacheMu       sync.RWMutex
	tagsCache     []ModelInfo
	tagsCacheTime time.Time
	tagsCacheTTL  time.Duration
	showCache     map[string]ollamaShowMetadata
	showCacheTTL  time.Duration
	nowFunc       func() time.Time
}

// NewOllamaProvider builds an Ollama provider.
func NewOllamaProvider(baseURL string, networkLogsEnabled bool) *OllamaProvider {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = ollamaBaseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	loggingTransport := NewLoggingTransportWithEnabled(nil, networkLogsEnabled)
	return &OllamaProvider{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   defaultTimeout,
			Transport: loggingTransport,
		},
		transport:    NewProviderTransport(ProviderTransportOptions{}),
		tagsCacheTTL: ollamaTagsCacheTTL,
		showCache:    make(map[string]ollamaShowMetadata),
		showCacheTTL: ollamaShowCacheTTL,
		nowFunc:      time.Now,
	}
}

func (p *OllamaProvider) now() time.Time {
	if p != nil && p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

// ID returns provider identifier.
func (p *OllamaProvider) ID() string {
	return "ollama"
}

// FetchCatalog returns the list of models known to Ollama, using a brief
// in-memory cache for /api/tags and per-model cached /api/show metadata to
// discover actual context lengths.
func (p *OllamaProvider) FetchCatalog() (*ModelCatalog, error) {
	now := p.now()
	p.cacheMu.RLock()
	if len(p.tagsCache) > 0 && now.Sub(p.tagsCacheTime) < p.tagsCacheTTL {
		cached := cloneOllamaModelInfos(p.tagsCache)
		p.cacheMu.RUnlock()
		return &ModelCatalog{Data: cached}, nil
	}
	p.cacheMu.RUnlock()

	return p.fetchCatalogUncached()
}

// RefreshCatalog invalidates cached tag and model metadata and re-queries Ollama.
func (p *OllamaProvider) RefreshCatalog() (*ModelCatalog, error) {
	p.cacheMu.Lock()
	p.tagsCache = nil
	p.tagsCacheTime = time.Time{}
	p.showCache = make(map[string]ollamaShowMetadata)
	p.cacheMu.Unlock()
	return p.fetchCatalogUncached()
}

func (p *OllamaProvider) fetchCatalogUncached() (*ModelCatalog, error) {
	ctx, cancel := context.WithTimeout(context.Background(), catalogFetchTimeout)
	defer cancel()

	data, err := p.transport.Do(ctx, p.httpClient, http.MethodGet, p.baseURL+"/api/tags", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("ollama list models: %w", err)
	}

	var result struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode ollama catalog: %w", err)
	}

	models := make([]ModelInfo, 0, len(result.Models))
	for _, entry := range result.Models {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		meta := p.lookupModelShowMetadata(ctx, name)
		contextLength := meta.contextLength
		if contextLength <= 0 {
			contextLength = ollamaDefaultContextLen
		}
		modality := "text"
		if meta.vision {
			modality = "text+image"
		}
		models = append(models, ModelInfo{
			ID:            "ollama/" + name,
			Name:          name,
			ContextLength: contextLength,
			Pricing: ModelPricing{
				Prompt:     0,
				Completion: 0,
			},
			PricingKnown: true,
			Architecture: Architecture{
				Modality: modality,
			},
			SupportedParameters: []string{"tools", "functions"},
		})
	}

	p.cacheMu.Lock()
	p.tagsCache = cloneOllamaModelInfos(models)
	p.tagsCacheTime = p.now()
	p.cacheMu.Unlock()

	return &ModelCatalog{Data: models}, nil
}

func (p *OllamaProvider) lookupModelShowMetadata(ctx context.Context, modelName string) ollamaShowMetadata {
	now := p.now()
	p.cacheMu.RLock()
	if cached, ok := p.showCache[modelName]; ok && now.Sub(cached.fetchedAt) < p.showCacheTTL {
		p.cacheMu.RUnlock()
		return cached
	}
	p.cacheMu.RUnlock()

	data, err := p.transport.Do(ctx, p.httpClient, http.MethodPost, p.baseURL+"/api/show", map[string]string{
		"name":  modelName,
		"model": modelName,
	}, nil)
	if err != nil {
		return ollamaShowMetadata{contextLength: ollamaDefaultContextLen}
	}

	meta := parseOllamaShowMetadata(data)
	meta.fetchedAt = p.now()

	p.cacheMu.Lock()
	if p.showCache == nil {
		p.showCache = make(map[string]ollamaShowMetadata)
	}
	p.showCache[modelName] = meta
	p.cacheMu.Unlock()

	return meta
}

func parseOllamaShowMetadata(data []byte) ollamaShowMetadata {
	var show struct {
		Parameters   string         `json:"parameters"`
		ModelInfo    map[string]any `json:"model_info"`
		Capabilities []string       `json:"capabilities"`
	}
	if err := json.Unmarshal(data, &show); err != nil {
		return ollamaShowMetadata{contextLength: ollamaDefaultContextLen}
	}

	meta := ollamaShowMetadata{
		contextLength: extractOllamaContextLength(show.Parameters, show.ModelInfo),
	}
	for _, capName := range show.Capabilities {
		if strings.EqualFold(strings.TrimSpace(capName), "vision") {
			meta.vision = true
			break
		}
	}
	return meta
}

func extractOllamaContextLength(parameters string, modelInfo map[string]any) int {
	if numCtx := extractOllamaNumCtxParameter(parameters); numCtx > 0 {
		return numCtx
	}
	if len(modelInfo) == 0 {
		return ollamaDefaultContextLen
	}
	if arch, ok := modelInfo["general.architecture"].(string); ok {
		arch = strings.TrimSpace(arch)
		if arch != "" {
			if n := parseOllamaPositiveInt(modelInfo[arch+".context_length"]); n > 0 {
				return n
			}
		}
	}
	if n := parseOllamaPositiveInt(modelInfo["context_length"]); n > 0 {
		return n
	}
	best := 0
	for key, val := range modelInfo {
		if strings.HasSuffix(key, ".context_length") {
			if n := parseOllamaPositiveInt(val); n > best {
				best = n
			}
		}
	}
	if best > 0 {
		return best
	}
	return ollamaDefaultContextLen
}

func extractOllamaNumCtxParameter(parameters string) int {
	for _, line := range strings.Split(parameters, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && strings.EqualFold(fields[0], "num_ctx") {
			if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func parseOllamaPositiveInt(raw any) int {
	switch v := raw.(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func cloneOllamaModelInfos(models []ModelInfo) []ModelInfo {
	out := make([]ModelInfo, len(models))
	for i, m := range models {
		out[i] = m
		out[i].SupportedParameters = append([]string(nil), m.SupportedParameters...)
	}
	return out
}

// GetModelInfo returns model metadata for a given ID.
func (p *OllamaProvider) GetModelInfo(modelID string) (*ModelInfo, error) {
	catalog, err := p.FetchCatalog()
	if err != nil {
		return nil, err
	}
	normalized := strings.TrimSpace(modelID)
	prefixed := normalized
	if !strings.HasPrefix(prefixed, "ollama/") {
		prefixed = "ollama/" + prefixed
	}
	for _, info := range catalog.Data {
		if info.ID == normalized || info.ID == prefixed {
			copied := info
			return &copied, nil
		}
	}
	return nil, fmt.Errorf("ollama model not found: %s", modelID)
}

// ChatCompletion executes a non-streaming chat request.
func (p *OllamaProvider) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	ollamaReq, err := p.buildRequest(req, false)
	if err != nil {
		return nil, err
	}

	data, err := p.transport.Do(ctx, p.httpClient, http.MethodPost, p.baseURL+"/api/chat", ollamaReq, nil)
	if err != nil {
		return nil, err
	}
	var chatResp ollamaChatResponse
	if err := json.Unmarshal(data, &chatResp); err != nil {
		return nil, fmt.Errorf("decode ollama response: %w", err)
	}

	msg := p.toModelMessage(chatResp.Message)
	usage := usageFromOllama(chatResp.PromptEvalCount, chatResp.EvalCount)

	return &ChatResponse{
		ID:                "",
		Model:             chatResp.Model,
		ExecutionIdentity: observedExecutionIdentity("", chatResp.Model, nil),
		Choices: []Choice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: finishReason(chatResp.DoneReason),
			},
		},
		Usage: usage,
	}, nil
}

// ChatCompletionStream streams responses from Ollama.
func (p *OllamaProvider) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	chunkChan := make(chan StreamChunk, 10)
	errChan := make(chan error, 1)

	go func() {
		defer close(chunkChan)
		defer close(errChan)
		if err := p.invokeStream(ctx, req, chunkChan); err != nil {
			errChan <- err
		}
	}()

	return chunkChan, errChan
}

func (p *OllamaProvider) invokeStream(ctx context.Context, req ChatRequest, chunkChan chan<- StreamChunk) error {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	ollamaReq, err := p.buildRequest(req, true)
	if err != nil {
		return err
	}

	body, err := p.transport.DoStream(ctx, p.httpClient, http.MethodPost, p.baseURL+"/api/chat", ollamaReq, func(r *http.Request) {
		r.Header.Set("Accept", "application/x-ndjson")
	})
	if err != nil {
		return err
	}
	defer body.Close()

	scanner := newProviderStreamScanner(body)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var chunkResp ollamaChatResponse
		if err := json.Unmarshal(line, &chunkResp); err != nil {
			return fmt.Errorf("decode ollama stream: %w", err)
		}

		delta := MessageDelta{
			Role:    chunkResp.Message.Role,
			Content: chunkResp.Message.Content,
		}
		if len(chunkResp.Message.ToolCalls) > 0 {
			delta.ToolCalls = toToolCallDeltas(chunkResp.Message.ToolCalls)
		}

		var finish *string
		if chunkResp.Done {
			reason := finishReason(chunkResp.DoneReason)
			finish = &reason
		}

		if delta.Role == "" && delta.Content == "" && len(delta.ToolCalls) == 0 && finish == nil {
			continue
		}

		stream := StreamChunk{
			Model:             chunkResp.Model,
			ExecutionIdentity: observedExecutionIdentity("", chunkResp.Model, nil),
			Choices: []StreamChoice{
				{
					Index:        0,
					Delta:        delta,
					FinishReason: finish,
				},
			},
		}

		if chunkResp.Done {
			usage := usageFromOllama(chunkResp.PromptEvalCount, chunkResp.EvalCount)
			stream.Usage = &usage
		}
		if err := validateStreamingToolCallIndices(stream); err != nil {
			return err
		}

		select {
		case chunkChan <- stream:
		case <-ctx.Done():
			return ctx.Err()
		}
		if chunkResp.Done {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read ollama stream: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// SetTimeout updates the Ollama client timeout (0 disables timeout).
func (p *OllamaProvider) SetTimeout(timeout time.Duration) {
	if p.httpClient != nil {
		p.httpClient.Timeout = timeout
	}
}

// SetRateLimit updates the Ollama transport rate limit (QPS) and burst size.
func (p *OllamaProvider) SetRateLimit(qps float64, burst int) {
	if p.transport != nil {
		p.transport.SetRateLimit(qps, burst)
	}
}

type ollamaChatRequest struct {
	Model    string           `json:"model"`
	Messages []ollamaMessage  `json:"messages"`
	Stream   bool             `json:"stream,omitempty"`
	Tools    []map[string]any `json:"tools,omitempty"`
	Options  map[string]any   `json:"options,omitempty"`
}

type ollamaMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content,omitempty"`
	ToolCalls  []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Name       string           `json:"name,omitempty"`
}

type ollamaToolCall struct {
	ID       string             `json:"id,omitempty"`
	Type     string             `json:"type,omitempty"`
	Function ollamaToolFunction `json:"function"`
}

type ollamaToolFunction struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type ollamaChatResponse struct {
	Model           string        `json:"model"`
	Message         ollamaMessage `json:"message"`
	Done            bool          `json:"done"`
	DoneReason      string        `json:"done_reason"`
	PromptEvalCount int           `json:"prompt_eval_count"`
	EvalCount       int           `json:"eval_count"`
}

func (p *OllamaProvider) buildRequest(req ChatRequest, stream bool) (*ollamaChatRequest, error) {
	messages := make([]ollamaMessage, 0, len(req.Messages))
	for _, msg := range req.Messages {
		converted, err := toOllamaMessage(msg)
		if err != nil {
			return nil, err
		}
		messages = append(messages, converted)
	}

	options := map[string]any{}
	if req.Temperature != 0 {
		options["temperature"] = req.Temperature
	}
	if req.MaxTokens > 0 {
		options["num_predict"] = req.MaxTokens
	}
	if len(options) == 0 {
		options = nil
	}

	ollamaReq := &ollamaChatRequest{
		Model:    req.Model,
		Messages: messages,
		Stream:   stream,
		Tools:    nil,
		Options:  options,
	}
	if len(req.Tools) > 0 {
		ollamaReq.Tools = req.Tools
	}
	return ollamaReq, nil
}

func toOllamaMessage(msg Message) (ollamaMessage, error) {
	content := ""
	if msg.Content != nil {
		content = messageContentToText(msg.Content)
	}
	out := ollamaMessage{
		Role:       msg.Role,
		Content:    content,
		ToolCallID: msg.ToolCallID,
		Name:       msg.Name,
	}
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]ollamaToolCall, 0, len(msg.ToolCalls))
		for _, call := range msg.ToolCalls {
			raw := rawArguments(call.Function.Arguments)
			out.ToolCalls = append(out.ToolCalls, ollamaToolCall{
				ID:   call.ID,
				Type: call.Type,
				Function: ollamaToolFunction{
					Name:      call.Function.Name,
					Arguments: raw,
				},
			})
		}
	}
	return out, nil
}

func (p *OllamaProvider) toModelMessage(msg ollamaMessage) Message {
	out := Message{
		Role:       msg.Role,
		Content:    msg.Content,
		ToolCallID: msg.ToolCallID,
		Name:       msg.Name,
	}
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]ToolCall, 0, len(msg.ToolCalls))
		for _, call := range msg.ToolCalls {
			arguments := string(bytes.TrimSpace(call.Function.Arguments))
			if arguments == "" {
				arguments = "{}"
			}
			callType := call.Type
			if callType == "" {
				callType = "function"
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID:   call.ID,
				Type: callType,
				Function: FunctionCall{
					Name:      call.Function.Name,
					Arguments: arguments,
				},
			})
		}
	}
	return out
}

func toToolCallDeltas(calls []ollamaToolCall) []ToolCallDelta {
	deltas := make([]ToolCallDelta, 0, len(calls))
	for i, call := range calls {
		args := string(bytes.TrimSpace(call.Function.Arguments))
		if args == "" {
			args = "{}"
		}
		callType := call.Type
		if callType == "" {
			callType = "function"
		}
		deltas = append(deltas, ToolCallDelta{
			Index: i,
			ID:    call.ID,
			Type:  callType,
			Function: &FunctionCallDelta{
				Name:      call.Function.Name,
				Arguments: args,
			},
		})
	}
	return deltas
}

func rawArguments(args string) json.RawMessage {
	args = strings.TrimSpace(args)
	if args == "" {
		return json.RawMessage([]byte(`{}`))
	}
	if !json.Valid([]byte(args)) {
		escaped, _ := json.Marshal(args)
		return json.RawMessage(escaped)
	}
	return json.RawMessage([]byte(args))
}

func usageFromOllama(promptTokens, completionTokens int) Usage {
	total := promptTokens + completionTokens
	return Usage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      total,
	}
}

func finishReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "stop"
	}
	return reason
}
