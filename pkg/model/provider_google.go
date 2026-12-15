package model

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const googleBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// GoogleProvider talks to the Gemini API.
type GoogleProvider struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	transport  *ProviderTransport
}

// googleModels is the curated Gemini catalog, flagship first. Prices are
// the paid tier per million tokens for global endpoints (ai.google.dev
// pricing, Dec 2026); CacheRead is the implicit and explicit cache read price.
var googleModels = []ModelInfo{
	{
		ID:                  "google/gemini-4-carbon",
		Name:                "Gemini 4 Carbon",
		ContextLength:       1048576,
		MaxCompletionTokens: 32768,
		Pricing:             ModelPricing{Prompt: 4.0, Completion: 20.0, CacheRead: 0.2},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: googleModelParameters,
	},
	{
		ID:                  "google/gemini-4-neon",
		Name:                "Gemini 4 Neon",
		ContextLength:       1048576,
		MaxCompletionTokens: 65536,
		Pricing:             ModelPricing{Prompt: 3.0, Completion: 15.0, CacheRead: 0.15},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: googleModelParameters,
	},
	{
		ID:                  "google/gemini-4-hydrogen",
		Name:                "Gemini 4 Hydrogen",
		ContextLength:       1048576,
		MaxCompletionTokens: 65536,
		Pricing:             ModelPricing{Prompt: 1.5, Completion: 7.5, CacheRead: 0.075},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: googleModelParameters,
	},
}

var googleModelParameters = []string{"tools", "functions", "tool_choice", "reasoning", "temperature", "structured_output"}

var googleModelIndex map[string]ModelInfo

func init() {
	googleModelIndex = make(map[string]ModelInfo, len(googleModels)+len(googleImageModels))
	for _, m := range append(append([]ModelInfo(nil), googleModels...), googleImageModels...) {
		googleModelIndex[m.ID] = m
	}
}

// NewGoogleProvider builds a provider for Gemini.
func NewGoogleProvider(apiKey, baseURL string, networkLogsEnabled bool) *GoogleProvider {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = googleBaseURL
	}
	transport := NewLoggingTransportWithEnabled(nil, networkLogsEnabled)
	retry := DefaultRetryConfig()
	retry.ServiceUnavailableInitialInterval = 5 * time.Second
	return &GoogleProvider{
		apiKey:  apiKey,
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   defaultTimeout,
			Transport: transport,
		},
		transport: NewProviderTransport(ProviderTransportOptions{RetryConfig: &retry}),
	}
}

// ID returns provider identifier.
func (p *GoogleProvider) ID() string {
	return "google"
}

// FetchCatalog provides curated metadata.
func (p *GoogleProvider) FetchCatalog() (*ModelCatalog, error) {
	all := append(append([]ModelInfo(nil), googleModels...), googleImageModels...)
	out := make([]ModelInfo, len(all))
	for i, m := range all {
		out[i] = m
		out[i].SupportedParameters = append([]string(nil), m.SupportedParameters...)
	}
	return &ModelCatalog{Data: out}, nil
}

// GetModelInfo looks up metadata for a model.
func (p *GoogleProvider) GetModelInfo(modelID string) (*ModelInfo, error) {
	modelID = strings.TrimSpace(modelID)
	if info, ok := googleModelIndex[modelID]; ok {
		return &info, nil
	}
	if !strings.Contains(modelID, "/") {
		if info, ok := googleModelIndex["google/"+modelID]; ok {
			return &info, nil
		}
	}
	return nil, fmt.Errorf("google model not found: %s", modelID)
}

func (p *GoogleProvider) setAuthHeaders(req *http.Request) {
	if p.apiKey != "" {
		req.Header.Set("x-goog-api-key", p.apiKey)
	}
}

// ChatCompletion runs a completion request.
func (p *GoogleProvider) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	payload, err := p.toGenerateContentRequest(req)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/models/%s:generateContent", strings.TrimRight(p.baseURL, "/"), url.PathEscape(payload.Model))
	data, err := p.transport.Do(ctx, p.httpClient, http.MethodPost, endpoint, payload, p.setAuthHeaders)
	if err != nil {
		return nil, err
	}

	var genResp googleResponse
	if err := json.Unmarshal(data, &genResp); err != nil {
		return nil, fmt.Errorf("decode google response: %w", err)
	}
	if genResp.Error != nil {
		return nil, googleInlineAPIError(genResp.Error)
	}

	return genResp.toChatResponse(payload.Model)
}

// ChatCompletionStream streams incremental SSE responses from Gemini's
// streamGenerateContent?alt=sse endpoint.
func (p *GoogleProvider) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	chunkChan := make(chan StreamChunk, 10)
	errChan := make(chan error, 1)

	go func() {
		defer close(chunkChan)
		defer close(errChan)

		if err := p.streamGenerateContent(ctx, req, chunkChan); err != nil {
			errChan <- err
		}
	}()

	return chunkChan, errChan
}

func (p *GoogleProvider) streamGenerateContent(ctx context.Context, req ChatRequest, chunkChan chan<- StreamChunk) error {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	payload, err := p.toGenerateContentRequest(req)
	if err != nil {
		return err
	}

	endpoint := fmt.Sprintf("%s/models/%s:streamGenerateContent?alt=sse", strings.TrimRight(p.baseURL, "/"), url.PathEscape(payload.Model))
	body, err := p.transport.DoStream(ctx, p.httpClient, http.MethodPost, endpoint, payload, p.setAuthHeaders)
	if err != nil {
		return err
	}
	defer body.Close()

	return parseGoogleSSEStream(ctx, body, payload.Model, chunkChan)
}

func parseGoogleSSEStream(ctx context.Context, r io.Reader, modelName string, chunkChan chan<- StreamChunk) error {
	reader := bufio.NewReader(r)
	// Some Gemini-compatible proxies or test servers return a single completed
	// JSON response even when alt=sse is requested. Consume that cleanly.
	for {
		first, err := reader.Peek(1)
		if err != nil {
			if err == io.EOF {
				return fmt.Errorf("google: empty SSE stream")
			}
			return fmt.Errorf("reading google SSE stream: %w", err)
		}
		if first[0] == '{' {
			var ev googleResponse
			if err := json.NewDecoder(reader).Decode(&ev); err != nil {
				return fmt.Errorf("decoding google JSON stream fallback: %w", err)
			}
			if ev.Error != nil {
				return googleInlineAPIError(ev.Error)
			}
			resp, err := ev.toChatResponse(modelName)
			if err != nil {
				return err
			}
			if len(resp.Choices) == 0 {
				return fmt.Errorf("google: empty response choices")
			}
			choice := resp.Choices[0]
			delta := toStreamDelta(choice.Message)
			usageCopy := resp.Usage
			finish := choice.FinishReason
			select {
			case chunkChan <- StreamChunk{
				ID:                resp.ID,
				Model:             resp.Model,
				ExecutionIdentity: resp.ExecutionIdentity,
				Choices: []StreamChoice{
					{
						Index:        0,
						Delta:        delta,
						FinishReason: &finish,
					},
				},
				Usage: &usageCopy,
			}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if !strings.ContainsRune(" \t\r\n", rune(first[0])) {
			break
		}
		_, _ = reader.ReadByte()
	}

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	toolCallIndex := 0
	sawToolCall := false
	sentRole := false
	events := 0
	var nativeParts []googlePart

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			return nil
		}

		var ev googleResponse
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("decoding google SSE chunk: %w", err)
		}
		if ev.Error != nil {
			return googleInlineAPIError(ev.Error)
		}

		var textBuilder, thoughtBuilder strings.Builder
		var toolDeltas []ToolCallDelta
		var finishReason *string
		var details []ReasoningDetail

		if len(ev.Candidates) > 0 {
			cand := ev.Candidates[0]
			for _, part := range cand.Content.Parts {
				nativeParts = appendGooglePart(nativeParts, part)
				if part.Thought {
					thoughtBuilder.WriteString(part.Text)
					continue
				}
				if part.Text != "" {
					textBuilder.WriteString(part.Text)
				}
				if part.FunctionCall != nil {
					sawToolCall = true
					callID := strings.TrimSpace(part.FunctionCall.ID)
					if callID == "" {
						callID = fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, toolCallIndex)
					}
					argsJSON := encodeGoogleArgs(part.FunctionCall.Args)
					toolDeltas = append(toolDeltas, ToolCallDelta{
						Index: toolCallIndex,
						ID:    callID,
						Type:  "function",
						Function: &FunctionCallDelta{
							Name:      part.FunctionCall.Name,
							Arguments: argsJSON,
						},
					})
					toolCallIndex++
				}
			}
			if rawFinish := strings.TrimSpace(cand.FinishReason); rawFinish != "" {
				normalized := normalizeGoogleFinishReason(rawFinish, sawToolCall)
				finishReason = &normalized
				details = googlePartsDetail(nativeParts)
			}
		}

		usage := ev.toUsage()
		hasUsage := usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.TotalTokens > 0
		content := textBuilder.String()
		thought := thoughtBuilder.String()

		if content == "" && thought == "" && len(toolDeltas) == 0 && finishReason == nil && !hasUsage {
			continue
		}

		delta := MessageDelta{
			Content:          content,
			Reasoning:        thought,
			ReasoningDetails: details,
			ToolCalls:        toolDeltas,
		}
		if !sentRole && (content != "" || len(toolDeltas) > 0) {
			delta.Role = "assistant"
			sentRole = true
		}

		chunk := StreamChunk{
			ID:                strings.TrimSpace(ev.ResponseID),
			Model:             "google/" + modelName,
			ExecutionIdentity: observedExecutionIdentity(ev.ResponseID, ev.ModelVersion, nil),
			Choices: []StreamChoice{
				{
					Index:        0,
					Delta:        delta,
					FinishReason: finishReason,
				},
			},
		}
		if hasUsage {
			usageCopy := usage
			chunk.Usage = &usageCopy
		}

		select {
		case chunkChan <- chunk:
			events++
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading google SSE stream: %w", err)
	}
	if events == 0 {
		return fmt.Errorf("google: empty SSE stream")
	}
	return nil
}

// SetTimeout updates the Google client timeout (0 disables timeout).
func (p *GoogleProvider) SetTimeout(timeout time.Duration) {
	if p.httpClient != nil {
		p.httpClient.Timeout = timeout
	}
}

// SetRateLimit updates the Google transport rate limit (QPS) and burst size.
func (p *GoogleProvider) SetRateLimit(qps float64, burst int) {
	if p.transport != nil {
		p.transport.SetRateLimit(qps, burst)
	}
}

func (p *GoogleProvider) toGenerateContentRequest(req ChatRequest) (*googleRequest, error) {
	payload := &googleRequest{
		Model: normalizeModelForProvider(req.Model, "google"),
	}
	genCfg := &googleGenerationConfig{
		MaxOutputTokens: req.MaxTokens,
		ThinkingConfig:  googleThinking(payload.Model, req),
	}
	if req.Temperature != 0 {
		temp := req.Temperature
		genCfg.Temperature = &temp
	}
	if genCfg.MaxOutputTokens > 0 || genCfg.Temperature != nil || genCfg.ThinkingConfig != nil {
		payload.GenerationConfig = genCfg
	}

	if len(req.Tools) > 0 {
		decls := toGoogleFunctionDeclarations(req.Tools)
		if len(decls) > 0 && req.ToolChoice != "none" {
			payload.Tools = []googleTool{{FunctionDeclarations: decls}}
		}
		if toolCfg := toGoogleToolConfig(req.ToolChoice); toolCfg != nil {
			payload.ToolConfig = toolCfg
		}
	}

	callIDToName := make(map[string]string)
	nativeCallIDs := make(map[string]string)

	leading := true
	for _, msg := range req.Messages {
		text := messageContentToText(msg.Content)
		if msg.Role != "system" {
			leading = false
		}
		switch msg.Role {
		case "system":
			if strings.TrimSpace(text) == "" {
				continue
			}
			if !leading {
				// Keep the cached system prefix stable; see systemReminder.
				payload.Contents = appendGoogleUserPart(payload.Contents, googlePart{Text: systemReminder(text)})
				continue
			}
			if payload.SystemInstruction == nil {
				payload.SystemInstruction = &googleContent{}
			}
			payload.SystemInstruction.Parts = append(payload.SystemInstruction.Parts, googlePart{Text: text})
		case "user":
			if n := len(payload.Contents); n > 0 && payload.Contents[n-1].Role == "user" {
				// Turns must alternate; a system reminder or tool results
				// already opened this user turn.
				payload.Contents[n-1].Parts = append(payload.Contents[n-1].Parts, googleUserParts(msg.Content, text)...)
				continue
			}
			payload.Contents = append(payload.Contents, googleContent{
				Role:  "user",
				Parts: googleUserParts(msg.Content, text),
			})
		case "assistant":
			if parts, ok := googleNativeParts(msg); ok {
				// Tool results answer the call IDs Gemini sent, which may be
				// empty where Buckley generated one.
				call := 0
				for _, part := range parts {
					if part.FunctionCall == nil {
						continue
					}
					if call < len(msg.ToolCalls) {
						callIDToName[msg.ToolCalls[call].ID] = part.FunctionCall.Name
						nativeCallIDs[msg.ToolCalls[call].ID] = part.FunctionCall.ID
					}
					call++
				}
				payload.Contents = append(payload.Contents, googleContent{Role: "model", Parts: parts})
				continue
			}
			var parts []googlePart
			if text != "" {
				parts = append(parts, googlePart{Text: text})
			}
			for _, call := range msg.ToolCalls {
				if call.ID != "" && call.Function.Name != "" {
					callIDToName[call.ID] = call.Function.Name
				}
				args := decodeGoogleArgs(call.Function.Arguments)
				parts = append(parts, googlePart{
					FunctionCall: &googleFunctionCall{
						ID:   call.ID,
						Name: call.Function.Name,
						Args: args,
					},
				})
			}
			if len(parts) == 0 {
				parts = []googlePart{{Text: ""}}
			}
			payload.Contents = append(payload.Contents, googleContent{
				Role:  "model",
				Parts: parts,
			})
		case "tool":
			fnName := strings.TrimSpace(msg.Name)
			if fnName == "" && msg.ToolCallID != "" {
				fnName = callIDToName[msg.ToolCallID]
			}
			if fnName == "" {
				fnName = "tool"
			}
			responseID := msg.ToolCallID
			if nativeID, ok := nativeCallIDs[responseID]; ok {
				responseID = nativeID
			}
			part := googlePart{
				FunctionResponse: &googleFunctionResponse{
					ID:       responseID,
					Name:     fnName,
					Response: decodeGoogleToolResponse(text),
				},
			}
			// Merge consecutive tool responses into a single user turn to preserve
			// Gemini's alternating model/user turn structure.
			n := len(payload.Contents)
			if n > 0 && payload.Contents[n-1].Role == "user" {
				payload.Contents[n-1].Parts = append(payload.Contents[n-1].Parts, part)
			} else {
				payload.Contents = append(payload.Contents, googleContent{
					Role:  "user",
					Parts: []googlePart{part},
				})
			}
		}
	}
	return payload, nil
}

func toGoogleFunctionDeclarations(rawTools []map[string]any) []googleFunctionDeclaration {
	decls := make([]googleFunctionDeclaration, 0, len(rawTools))
	for _, raw := range rawTools {
		fn, _ := raw["function"].(map[string]any)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		description, _ := fn["description"].(string)
		var params map[string]any
		if rawParams, ok := fn["parameters"].(map[string]any); ok && len(rawParams) > 0 {
			params = sanitizeGoogleSchema(rawParams)
		}
		decls = append(decls, googleFunctionDeclaration{
			Name:        name,
			Description: description,
			Parameters:  params,
		})
	}
	return decls
}

func sanitizeGoogleSchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		if k == "$schema" || k == "additionalProperties" {
			continue
		}
		switch nested := v.(type) {
		case map[string]any:
			out[k] = sanitizeGoogleSchema(nested)
		case []any:
			cloned := make([]any, len(nested))
			for i, item := range nested {
				if m, ok := item.(map[string]any); ok {
					cloned[i] = sanitizeGoogleSchema(m)
				} else {
					cloned[i] = item
				}
			}
			out[k] = cloned
		default:
			out[k] = v
		}
	}
	return out
}

func toGoogleToolConfig(choice string) *googleToolConfig {
	choice = strings.TrimSpace(choice)
	switch choice {
	case "":
		return nil
	case "auto":
		return &googleToolConfig{FunctionCallingConfig: &googleFunctionCallingConfig{Mode: "AUTO"}}
	case "none":
		return &googleToolConfig{FunctionCallingConfig: &googleFunctionCallingConfig{Mode: "NONE"}}
	case "required":
		return &googleToolConfig{FunctionCallingConfig: &googleFunctionCallingConfig{Mode: "ANY"}}
	default:
		return &googleToolConfig{
			FunctionCallingConfig: &googleFunctionCallingConfig{
				Mode:                 "ANY",
				AllowedFunctionNames: []string{choice},
			},
		}
	}
}

func decodeGoogleArgs(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil || out == nil {
		return map[string]any{"raw": raw}
	}
	return out
}

func encodeGoogleArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func decodeGoogleToolResponse(text string) map[string]any {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
			return obj
		}
	}
	return map[string]any{"result": text}
}

func normalizeGoogleFinishReason(raw string, hasToolCalls bool) string {
	raw = strings.TrimSpace(raw)
	if hasToolCalls && (raw == "" || strings.EqualFold(raw, "STOP")) {
		return "tool_calls"
	}
	switch strings.ToUpper(raw) {
	case "", "STOP":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	}
	return strings.ToLower(raw)
}

func googleInlineAPIError(errObj *googleErrorDetail) *APIError {
	statusCode := errObj.Code
	if statusCode == 0 {
		statusCode = http.StatusBadGateway
	}
	message := strings.TrimSpace(errObj.Message)
	if message == "" {
		message = "google provider returned an error"
	}
	return &APIError{
		StatusCode: statusCode,
		Message:    message,
		Type:       errObj.Status,
		Provider:   "google",
		Retryable:  statusCode == http.StatusTooManyRequests || statusCode >= 500,
	}
}

type googleRequest struct {
	Model             string                  `json:"-"`
	Contents          []googleContent         `json:"contents"`
	SystemInstruction *googleContent          `json:"systemInstruction,omitempty"`
	Tools             []googleTool            `json:"tools,omitempty"`
	ToolConfig        *googleToolConfig       `json:"toolConfig,omitempty"`
	GenerationConfig  *googleGenerationConfig `json:"generationConfig,omitempty"`
}

type googleTool struct {
	FunctionDeclarations []googleFunctionDeclaration `json:"functionDeclarations,omitempty"`
}

type googleFunctionDeclaration struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type googleToolConfig struct {
	FunctionCallingConfig *googleFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

type googleFunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type googleGenerationConfig struct {
	MaxOutputTokens int                   `json:"maxOutputTokens,omitempty"`
	Temperature     *float64              `json:"temperature,omitempty"`
	ThinkingConfig  *googleThinkingConfig `json:"thinkingConfig,omitempty"`
}

type googleThinkingConfig struct {
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
	IncludeThoughts bool   `json:"includeThoughts,omitempty"`
}

type googleContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []googlePart `json:"parts"`
}

type googlePart struct {
	Text             string                  `json:"text,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
	InlineData       *googleBlob             `json:"inlineData,omitempty"`
	FileData         *googleFileData         `json:"fileData,omitempty"`
	FunctionCall     *googleFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *googleFunctionResponse `json:"functionResponse,omitempty"`
}

type googleBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type googleFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type googleFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type googleFunctionResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type googleErrorDetail struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

type googleResponse struct {
	ResponseID   string `json:"responseId"`
	ModelVersion string `json:"modelVersion"`
	Candidates   []struct {
		Content      googleContent `json:"content"`
		FinishReason string        `json:"finishReason"`
	} `json:"candidates"`
	Usage struct {
		PromptTokens        int `json:"promptTokenCount"`
		CandidateTokens     int `json:"candidatesTokenCount"`
		TotalTokens         int `json:"totalTokenCount"`
		CachedContentTokens int `json:"cachedContentTokenCount"`
		ThoughtsTokens      int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error *googleErrorDetail `json:"error,omitempty"`
}

func (g googleResponse) toUsage() Usage {
	total := g.Usage.TotalTokens
	if total == 0 && (g.Usage.PromptTokens > 0 || g.Usage.CandidateTokens > 0) {
		total = g.Usage.PromptTokens + g.Usage.CandidateTokens + g.Usage.ThoughtsTokens
	}
	// candidatesTokenCount leaves out thinking, which is billed as output.
	usage := Usage{
		PromptTokens:     g.Usage.PromptTokens,
		CompletionTokens: g.Usage.CandidateTokens + g.Usage.ThoughtsTokens,
		TotalTokens:      total,
	}
	if g.Usage.CachedContentTokens > 0 {
		usage.PromptTokensDetails = &PromptTokensDetails{
			CachedTokens: g.Usage.CachedContentTokens,
		}
	}
	if g.Usage.ThoughtsTokens > 0 {
		usage.CompletionTokenDetails = &CompletionTokenDetails{
			ReasoningTokens: g.Usage.ThoughtsTokens,
		}
	}
	return usage
}

func (g googleResponse) toChatResponse(model string) (*ChatResponse, error) {
	if len(g.Candidates) == 0 {
		return nil, fmt.Errorf("no candidates returned from google provider")
	}
	var textParts, thoughtParts []string
	var toolCalls []ToolCall
	for idx, part := range g.Candidates[0].Content.Parts {
		if part.Thought {
			if part.Text != "" {
				thoughtParts = append(thoughtParts, part.Text)
			}
			continue
		}
		if part.Text != "" {
			textParts = append(textParts, part.Text)
		}
		if part.FunctionCall != nil {
			callID := strings.TrimSpace(part.FunctionCall.ID)
			if callID == "" {
				callID = fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, idx)
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:   callID,
				Type: "function",
				Function: FunctionCall{
					Name:      part.FunctionCall.Name,
					Arguments: encodeGoogleArgs(part.FunctionCall.Args),
				},
			})
		}
	}
	content := strings.Join(textParts, "\n")
	finishReason := normalizeGoogleFinishReason(g.Candidates[0].FinishReason, len(toolCalls) > 0)
	msg := Message{
		Role:             "assistant",
		Content:          content,
		ToolCalls:        toolCalls,
		Reasoning:        strings.Join(thoughtParts, "\n"),
		ReasoningDetails: googlePartsDetail(g.Candidates[0].Content.Parts),
	}

	return &ChatResponse{
		ID:    strings.TrimSpace(g.ResponseID),
		Model: "google/" + model,
		Choices: []Choice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: finishReason,
			},
		},
		Usage:             g.toUsage(),
		UsagePresent:      g.Usage.PromptTokens > 0 || g.Usage.CandidateTokens > 0 || g.Usage.TotalTokens > 0,
		ExecutionIdentity: observedExecutionIdentity(g.ResponseID, g.ModelVersion, nil),
	}, nil
}

// googlePartsFormat marks a ReasoningDetail holding a Gemini model turn's
// native parts. Gemini 3 and later sign their thinking: a function call sent
// back without its thoughtSignature is rejected, so the turn is replayed
// verbatim.
const googlePartsFormat = "google-gemini-parts-v1"

// googlePartsDetail preserves a model turn's parts when any part carries a
// thought signature.
func googlePartsDetail(parts []googlePart) []ReasoningDetail {
	signed := false
	for _, part := range parts {
		if part.ThoughtSignature != "" {
			signed = true
			break
		}
	}
	if !signed {
		return nil
	}
	data, err := json.Marshal(parts)
	if err != nil {
		return nil
	}
	return []ReasoningDetail{{Type: "reasoning.encrypted", Format: googlePartsFormat, Data: string(data)}}
}

// googleNativeParts restores a model turn preserved by googlePartsDetail.
func googleNativeParts(msg Message) ([]googlePart, bool) {
	for _, detail := range msg.ReasoningDetails {
		if detail.Format != googlePartsFormat {
			continue
		}
		var parts []googlePart
		if err := json.Unmarshal([]byte(detail.Data), &parts); err != nil || len(parts) == 0 {
			return nil, false
		}
		return parts, true
	}
	return nil, false
}

// appendGooglePart accumulates streamed parts, joining unsigned text
// fragments of the same kind so the replayed turn matches the one Gemini sent.
func appendGooglePart(parts []googlePart, part googlePart) []googlePart {
	n := len(parts)
	if part.Text == "" && part.FunctionCall == nil && part.InlineData == nil && part.FileData == nil {
		// An empty part (Gemini ends a stream with {"text":""}) carries no
		// data, which the API rejects on replay; a bare signature belongs to
		// the part before it.
		if n > 0 && part.ThoughtSignature != "" && parts[n-1].ThoughtSignature == "" {
			parts[n-1].ThoughtSignature = part.ThoughtSignature
		}
		return parts
	}
	if n > 0 && part.Text != "" && part.FunctionCall == nil && part.InlineData == nil {
		last := &parts[n-1]
		if last.FunctionCall == nil && last.InlineData == nil && last.ThoughtSignature == "" && last.Thought == part.Thought && last.Text != "" {
			last.Text += part.Text
			last.ThoughtSignature = part.ThoughtSignature
			return parts
		}
	}
	return append(parts, part)
}

// googleThinking maps a reasoning effort to a Gemini thinking level. Gemini
// 3 and later always think, so turning reasoning off asks for the lowest
// level; only Gemini 4 takes xhigh.
func googleThinking(model string, req ChatRequest) *googleThinkingConfig {
	includeThoughts := req.IncludeReasoning != nil && *req.IncludeReasoning
	if req.Reasoning == nil && !includeThoughts {
		return nil
	}
	cfg := &googleThinkingConfig{IncludeThoughts: includeThoughts}
	if req.Reasoning != nil {
		if req.Reasoning.Enabled != nil && !*req.Reasoning.Enabled {
			cfg.ThinkingLevel = "low"
		} else {
			switch effort := strings.ToLower(strings.TrimSpace(req.Reasoning.Effort)); effort {
			case "minimal", "low":
				cfg.ThinkingLevel = "low"
			case "medium", "high":
				cfg.ThinkingLevel = effort
			case "xhigh", "max":
				cfg.ThinkingLevel = "high"
				if strings.HasPrefix(model, "gemini-4") {
					cfg.ThinkingLevel = "xhigh"
				}
			}
		}
	}
	if cfg.ThinkingLevel == "" && !cfg.IncludeThoughts {
		return nil
	}
	return cfg
}

// googleUserParts converts a user message, keeping images as inline data
// (data: URLs) or file references.
func googleUserParts(content any, text string) []googlePart {
	parts, ok := content.([]ContentPart)
	if !ok || !contentHasImage(parts) {
		return []googlePart{{Text: text}}
	}
	out := make([]googlePart, 0, len(parts))
	for _, part := range parts {
		switch {
		case part.ImageURL != nil && part.ImageURL.URL != "":
			out = append(out, googleImagePart(part.ImageURL.URL))
		case (part.Type == "" || part.Type == "text") && part.Text != "":
			out = append(out, googlePart{Text: part.Text})
		}
	}
	return out
}

func googleImagePart(url string) googlePart {
	if rest, ok := strings.CutPrefix(url, "data:"); ok {
		if meta, data, ok := strings.Cut(rest, ","); ok {
			if mimeType, ok := strings.CutSuffix(meta, ";base64"); ok {
				return googlePart{InlineData: &googleBlob{MimeType: mimeType, Data: data}}
			}
		}
	}
	return googlePart{FileData: &googleFileData{FileURI: url}}
}

func appendGoogleUserPart(contents []googleContent, part googlePart) []googleContent {
	if n := len(contents); n > 0 && contents[n-1].Role == "user" {
		contents[n-1].Parts = append(contents[n-1].Parts, part)
		return contents
	}
	return append(contents, googleContent{Role: "user", Parts: []googlePart{part}})
}
