package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const anthropicBaseURL = "https://api.anthropic.com"

// claudeRule is what a Claude 5 model accepts beyond the shared request shape.
type claudeRule struct {
	name               string
	canDisableThinking bool // thinking: {type: "disabled"} is accepted
	canForceTool       bool // a forced tool_choice is accepted
}

// claudeRules lists the Claude 5 models whose thinking is adaptive and
// whose sampling parameters are rejected. Fable and Opus 5.5 always think;
// Sonnet 5.5 returns a 400 for thinking disabled; Haiku 5.5 accepts it. Fable,
// Opus 5.5 and Sonnet 5.5 return a 400 for a forced tool_choice.
var claudeRules = map[string]claudeRule{
	"claude-fable-5-2":  {name: "Claude Fable 5.2"},
	"claude-opus-5-5":   {name: "Claude Opus 5.5"},
	"claude-sonnet-5-5": {name: "Claude Sonnet 5.5"},
	"claude-haiku-5-5":  {name: "Claude Haiku 5.5", canDisableThinking: true, canForceTool: true},
}

// claude5DefaultMaxTokens is the output limit sent when the caller sets none.
const claude5DefaultMaxTokens = 32000

// retiredClaudeModel reports a Claude model older than the supported line:
// Opus, Sonnet and Haiku before 5.5, and Fable before 5.2. Names Buckley
// cannot parse, including future families, are not retired.
func retiredClaudeModel(model string) bool {
	rest, ok := strings.CutPrefix(model, "claude-")
	if !ok {
		return false
	}
	if strings.HasPrefix(rest, "2") || strings.HasPrefix(rest, "3") || strings.HasPrefix(rest, "instant") {
		return true
	}
	family, version, ok := strings.Cut(rest, "-")
	if !ok {
		return false
	}
	major, minor := 0, 0
	parts := strings.SplitN(version, "-", 3)
	if _, err := fmt.Sscanf(parts[0], "%d", &major); err != nil {
		return false
	}
	if len(parts) > 1 && len(parts[1]) <= 2 {
		fmt.Sscanf(parts[1], "%d", &minor)
	}
	floor := map[string][2]int{"opus": {5, 5}, "sonnet": {5, 5}, "haiku": {5, 5}, "fable": {5, 2}}[family]
	if floor == [2]int{} {
		return false
	}
	return major < floor[0] || major == floor[0] && minor < floor[1]
}

func claudeRequestRules(model string) (claudeRule, bool) {
	rule, ok := claudeRules[model]
	return rule, ok
}

// AnthropicProvider calls the Claude Messages API.
type AnthropicProvider struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	transport  *ProviderTransport
	version    string
	overrides  catalogOverrides
}

var anthropicModels = []ModelInfo{
	{
		ID:                  "anthropic/claude-fable-5-2",
		Name:                "Claude Fable 5.2",
		ContextLength:       1000000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 8.0, Completion: 40.0, CacheRead: 0.20, CacheWrite: 10.0, CacheWrite1h: 16.0},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "reasoning"},
	},
	{
		ID:                  "anthropic/claude-sonnet-5-5",
		Name:                "Claude Sonnet 5.5",
		ContextLength:       1000000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 2.0, Completion: 10.0, CacheRead: 0.10, CacheWrite: 2.5, CacheWrite1h: 4.0},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "reasoning"},
	},
	{
		ID:                  "anthropic/claude-haiku-5-5",
		Name:                "Claude Haiku 5.5",
		ContextLength:       1000000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 0.10, Completion: 0.50, CacheRead: 0.01, CacheWrite: 0.125, CacheWrite1h: 0.20},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "reasoning"},
	},
	{
		ID:                  "anthropic/claude-opus-5-5",
		Name:                "Claude Opus 5.5",
		ContextLength:       1000000,
		MaxCompletionTokens: 128000,
		Pricing:             ModelPricing{Prompt: 4.0, Completion: 20.0, CacheRead: 0.20, CacheWrite: 5.0, CacheWrite1h: 8.0},
		PricingKnown:        true,
		Architecture:        Architecture{Modality: "text+image"},
		SupportedParameters: []string{"tools", "tool_choice", "reasoning"},
	},
}

var anthropicModelIndex map[string]ModelInfo

func init() {
	anthropicModelIndex = make(map[string]ModelInfo, len(anthropicModels))
	for _, m := range anthropicModels {
		anthropicModelIndex[m.ID] = m
	}
}

// NewAnthropicProvider builds an Anthropic provider.
func NewAnthropicProvider(apiKey, baseURL string, networkLogsEnabled bool) *AnthropicProvider {
	baseURL = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(baseURL), "/"), "/v1")
	if baseURL == "" {
		baseURL = anthropicBaseURL
	}
	transport := NewLoggingTransportWithEnabled(nil, networkLogsEnabled)
	return &AnthropicProvider{
		apiKey:  apiKey,
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   defaultTimeout,
			Transport: transport,
		},
		transport: NewProviderTransport(ProviderTransportOptions{}),
		version:   "2023-06-01",
	}
}

// ID returns provider identifier.
func (p *AnthropicProvider) ID() string {
	return "anthropic"
}

// catalog is the configured overrides, named for this provider even when the
// provider was built without a config.
func (p *AnthropicProvider) catalog() catalogOverrides {
	o := p.overrides
	o.prefix = "anthropic/"
	return o
}

// FetchCatalog returns static catalog entries, with configured models and
// prices.
func (p *AnthropicProvider) FetchCatalog() (*ModelCatalog, error) {
	return &ModelCatalog{Data: p.catalog().apply(anthropicModels)}, nil
}

// GetModelInfo looks up metadata by ID, bare or qualified.
func (p *AnthropicProvider) GetModelInfo(modelID string) (*ModelInfo, error) {
	if strings.Contains(modelID, "/") && !strings.HasPrefix(modelID, "anthropic/") {
		return nil, fmt.Errorf("anthropic model not found: %s", modelID)
	}
	modelID = normalizeModelForProvider(modelID, "anthropic")
	if info, ok := p.catalog().lookup(anthropicModels, anthropicModelIndex, modelID); ok {
		return &info, nil
	}
	return nil, fmt.Errorf("anthropic model not found: %s", modelID)
}

// ChatCompletion executes a non-streaming request.
func (p *AnthropicProvider) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	anthReq, err := p.toAnthropicRequest(req, false)
	if err != nil {
		return nil, err
	}

	anthropicResp, err := p.send(ctx, anthReq)
	if err != nil {
		return nil, err
	}
	if anthReq.requiredTool != "" && !anthropicResp.calledTool(anthReq.requiredTool) {
		// The model answered in text although the caller required a tool.
		// Show it its answer and ask once more for the tool call.
		first := anthropicResp
		anthReq.Messages = append(anthReq.Messages,
			anthropicMessage{Role: "assistant", Content: first.Content},
			anthropicMessage{Role: "user", Content: []anthropicContent{{Type: "text", Text: forcedToolInstruction(anthReq.requiredTool) + " Call it now."}}},
		)
		anthropicResp, err = p.send(ctx, anthReq)
		if err != nil {
			return nil, err
		}
		anthropicResp.Usage = first.Usage.plus(anthropicResp.Usage)
		if !anthropicResp.calledTool(anthReq.requiredTool) {
			return nil, fmt.Errorf("anthropic: %s did not call the required tool after a retry", anthReq.Model)
		}
	}
	return anthropicResp.toChatResponse()
}

func (p *AnthropicProvider) send(ctx context.Context, anthReq *anthropicRequest) (anthropicResponse, error) {
	anthReq.bindThinking()
	setHeaders := func(r *http.Request) {
		p.setAuthHeaders(r)
		if anthReq.Thinking != nil && anthReq.Thinking.BlockBinding != nil {
			r.Header.Add("anthropic-beta", anthropicThinkingBindingBeta)
		}
	}
	data, err := p.transport.Do(ctx, p.httpClient, "POST", p.baseURL+"/v1/messages", anthReq, setHeaders)
	if isStaleThinkingError(err) {
		// Signed thinking is bound to the exact prior conversation and the
		// API names only one stale block per rejection, so replay none.
		dropThinkingBlocks(anthReq.Messages)
		anthReq.bindThinking()
		data, err = p.transport.Do(ctx, p.httpClient, "POST", p.baseURL+"/v1/messages", anthReq, setHeaders)
	}
	if err != nil {
		return anthropicResponse{}, err
	}
	var anthropicResp anthropicResponse
	if err := json.Unmarshal(data, &anthropicResp); err != nil {
		return anthropicResponse{}, fmt.Errorf("decode anthropic response: %w", err)
	}
	return anthropicResp, nil
}

// forcedToolInstruction asks for a tool call in words, for models that
// reject a forced tool_choice.
func forcedToolInstruction(choice string) string {
	if choice == "required" {
		return "Respond only by calling one of the provided tools with complete arguments. Do not reply with text alone."
	}
	return fmt.Sprintf("Respond only by calling the %s tool with complete arguments. Do not reply with text alone.", choice)
}

// calledTool reports whether the response holds a call that satisfies a
// forced tool_choice: any tool for "required", else the named tool.
func (a anthropicResponse) calledTool(choice string) bool {
	for _, c := range a.Content {
		if c.Type == "tool_use" && (choice == "required" || c.Name == choice) {
			return true
		}
	}
	return false
}

// plus adds two responses' token counts, for a request sent twice.
func (u anthropicUsage) plus(next anthropicUsage) anthropicUsage {
	u.InputTokens += next.InputTokens
	u.OutputTokens += next.OutputTokens
	u.CacheReadTokens += next.CacheReadTokens
	u.CacheWriteTokens += next.CacheWriteTokens
	u.CacheCreation.OneHourTokens += next.CacheCreation.OneHourTokens
	u.OutputDetails.ThinkingTokens += next.OutputDetails.ThinkingTokens
	return u
}

// isStaleThinkingError reports whether err rejects a replayed thinking
// signature bound to a different conversation prefix.
func isStaleThinkingError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return false
	}
	return strings.Contains(apiErr.Message, "Invalid signature in thinking block") ||
		strings.Contains(apiErr.Message, "prefix_mismatch_behavior")
}
func dropThinkingBlocks(messages []anthropicMessage) {
	for i := range messages {
		var kept []anthropicContent
		for _, block := range messages[i].Content {
			if block.Type != "thinking" && block.Type != "redacted_thinking" {
				kept = append(kept, block)
			}
		}
		if len(kept) == 0 {
			kept = []anthropicContent{{Type: "text", Text: "(no visible response)"}}
		}
		messages[i].Content = kept
	}
}

func (p *AnthropicProvider) setAuthHeaders(req *http.Request) {
	req.Header.Set("x-api-key", p.apiKey)
	req.Header.Set("anthropic-version", p.version)
}

// ChatCompletionStream delivers native Messages events. A forced tool may
// require a corrective turn, so its provisional answer stays buffered.
func (p *AnthropicProvider) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	chunkChan := make(chan StreamChunk, 1)
	errChan := make(chan error, 1)

	go func() {
		defer close(chunkChan)
		defer close(errChan)

		if req.ToolChoice == "" || req.ToolChoice == "auto" || req.ToolChoice == "none" {
			if err := p.streamMessages(ctx, req, chunkChan); err != nil {
				errChan <- err
			}
			return
		}
		resp, err := p.ChatCompletion(ctx, req)
		if err != nil {
			errChan <- err
			return
		}

		if len(resp.Choices) == 0 {
			errChan <- fmt.Errorf("anthropic: empty response choices")
			return
		}

		chunkChan <- StreamChunk{
			ID:                resp.ID,
			Model:             resp.Model,
			ExecutionIdentity: cloneExecutionIdentity(resp.ExecutionIdentity),
			Choices: []StreamChoice{
				{
					Index:        0,
					Delta:        toStreamDelta(resp.Choices[0].Message),
					FinishReason: &resp.Choices[0].FinishReason,
				},
			},
			Usage: &resp.Usage,
		}
	}()

	return chunkChan, errChan
}

// SetTimeout updates the Anthropic client timeout (0 disables timeout).
func (p *AnthropicProvider) SetTimeout(timeout time.Duration) {
	if p.httpClient != nil {
		p.httpClient.Timeout = timeout
	}
}

func (p *AnthropicProvider) toAnthropicRequest(req ChatRequest, stream bool) (*anthropicRequest, error) {
	anthReq := &anthropicRequest{
		Model:        normalizeModelForProvider(req.Model, "anthropic"),
		MaxTokens:    req.MaxTokens,
		Temperature:  req.Temperature,
		Stream:       stream,
		CacheControl: req.CacheControl,
	}
	if retiredClaudeModel(anthReq.Model) {
		return nil, fmt.Errorf("anthropic: %s is retired in Buckley; use claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5 or claude-fable-5-2", anthReq.Model)
	}
	rule, claude5 := claudeRequestRules(anthReq.Model)
	if anthReq.MaxTokens == 0 {
		// Claude 5 models think adaptively inside max_tokens; a small limit
		// lets thinking spend it all and the answer comes back empty.
		anthReq.MaxTokens = 8192
		if claude5 {
			anthReq.MaxTokens = claude5DefaultMaxTokens
		}
	}
	forcedTool := ""
	if claude5 {
		// Claude 5 models think adaptively and reject sampling parameters.
		anthReq.Temperature = 0
		if !rule.canForceTool && len(req.Tools) > 0 && req.ToolChoice != "" && req.ToolChoice != "auto" && req.ToolChoice != "none" {
			// These models return a 400 for a forced tool_choice. Ask for the
			// tool in the system prompt instead, send tool_choice auto, and let
			// ChatCompletion retry once when no tool call comes back.
			forcedTool = req.ToolChoice
			req.ToolChoice = "auto"
			if req.Reasoning != nil && req.Reasoning.Enabled != nil && !*req.Reasoning.Enabled && !rule.canDisableThinking {
				// Callers turn thinking off only because some models cannot
				// think and answer a forced tool call; auto tool choice can.
				reasoning := *req.Reasoning
				reasoning.Enabled = nil
				req.Reasoning = &reasoning
			}
		}
		if req.Reasoning != nil {
			if req.Reasoning.Enabled != nil && !*req.Reasoning.Enabled {
				if !rule.canDisableThinking {
					return nil, fmt.Errorf("anthropic: %s cannot disable thinking; select a lower effort", rule.name)
				}
				anthReq.Thinking = &anthropicThinkingConfig{Type: "disabled"}
			}
			if effort := strings.ToLower(strings.TrimSpace(req.Reasoning.Effort)); effort != "" {
				switch effort {
				case "low", "medium", "high", "xhigh", "max":
					anthReq.OutputConfig = &anthropicOutputConfig{Effort: effort}
				case "off", "none":
					if !rule.canDisableThinking {
						return nil, fmt.Errorf("anthropic: %s cannot disable thinking; select a lower effort", rule.name)
					}
					anthReq.Thinking = &anthropicThinkingConfig{Type: "disabled"}
				default:
					return nil, fmt.Errorf("anthropic: unsupported effort %q", effort)
				}
			}
		}
		if !rule.canForceTool && req.ToolChoice != "" && req.ToolChoice != "auto" && req.ToolChoice != "none" {
			// A forced tool_choice with no tools to choose from.
			return nil, fmt.Errorf("anthropic: %s requires automatic tool choice", rule.name)
		}
	}

	var systemParts []string
	leading := true
	for _, msg := range req.Messages {
		if msg.Role != "system" {
			leading = false
		}
		switch msg.Role {
		case "system":
			text := messageContentToText(msg.Content)
			if strings.TrimSpace(text) == "" {
				continue
			}
			if leading {
				systemParts = append(systemParts, text)
				continue
			}
			// A later system message (a summary or a harness note) goes in
			// the conversation; folding it into the top-level system would
			// rewrite the cached tools and system prefix every turn.
			anthReq.Messages = appendAnthropicUserBlock(anthReq.Messages, anthropicContent{Type: "text", Text: systemReminder(text)})
		case "user", "assistant":
			content, err := anthropicMessageContent(msg)
			if err != nil {
				return nil, err
			}
			if len(content) == 0 {
				continue
			}
			if n := len(anthReq.Messages); msg.Role == "user" && n > 0 && anthReq.Messages[n-1].Role == "user" {
				// A system reminder or tool results already opened this
				// user turn; turns must alternate.
				anthReq.Messages[n-1].Content = append(anthReq.Messages[n-1].Content, content...)
				continue
			}
			anthReq.Messages = append(anthReq.Messages, anthropicMessage{
				Role:    msg.Role,
				Content: content,
			})
		case "tool":
			// Anthropic requires tool_result blocks in a user message.
			// Merge consecutive tool results into the preceding user message
			// to maintain required user/assistant alternation.
			toolResult := anthropicContent{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
				Content:   messageContentToText(msg.Content),
			}
			n := len(anthReq.Messages)
			if n > 0 && anthReq.Messages[n-1].Role == "user" {
				anthReq.Messages[n-1].Content = append(anthReq.Messages[n-1].Content, toolResult)
			} else {
				anthReq.Messages = append(anthReq.Messages, anthropicMessage{
					Role:    "user",
					Content: []anthropicContent{toolResult},
				})
			}
		}
	}

	if forcedTool != "" {
		anthReq.requiredTool = forcedTool
		instruction := anthropicContent{Type: "text", Text: forcedToolInstruction(forcedTool)}
		if n := len(anthReq.Messages); n > 0 && anthReq.Messages[n-1].Role == "user" {
			anthReq.Messages = appendAnthropicUserBlock(anthReq.Messages, instruction)
		} else {
			systemParts = append(systemParts, instruction.Text)
		}
	}
	if len(systemParts) > 0 {
		system := strings.Join(systemParts, "\n\n")
		if req.PromptCache != nil && req.PromptCache.Enabled {
			// A breakpoint on the system prompt caches the tools and system
			// prompt together, whatever follows them.
			anthReq.System = []anthropicContent{{
				Type:         "text",
				Text:         system,
				CacheControl: &CacheControl{Type: promptCacheControlType, TTL: req.PromptCache.TTL},
			}}
		} else {
			anthReq.System = system
		}
	}
	if len(req.Tools) > 0 && req.ToolChoice != "none" {
		anthReq.Tools = toAnthropicTools(req.Tools)
		anthReq.ToolChoice = toAnthropicToolChoice(req.ToolChoice)
	}

	return anthReq, nil
}

// anthropicRequest maps to Anthropics messages payload.
type anthropicRequest struct {
	Model        string                   `json:"model"`
	System       any                      `json:"system,omitempty"` // a string, or text blocks with cache_control
	Messages     []anthropicMessage       `json:"messages"`
	MaxTokens    int                      `json:"max_tokens"`
	Temperature  float64                  `json:"temperature,omitempty"`
	Stream       bool                     `json:"stream"`
	Tools        []anthropicTool          `json:"tools,omitempty"`
	ToolChoice   *anthropicToolChoice     `json:"tool_choice,omitempty"`
	Metadata     map[string]string        `json:"metadata,omitempty"`
	OutputConfig *anthropicOutputConfig   `json:"output_config,omitempty"`
	Thinking     *anthropicThinkingConfig `json:"thinking,omitempty"`
	CacheControl *CacheControl            `json:"cache_control,omitempty"`
	// requiredTool is the forced tool_choice ("required" or a tool name) that
	// was sent as auto because the model rejects forced tool use.
	requiredTool string
}

const anthropicThinkingBindingBeta = "thinking-binding-controls-2026-08-01"

type anthropicThinkingConfig struct {
	Type         string                 `json:"type,omitempty"`
	BlockBinding *anthropicBlockBinding `json:"block_binding,omitempty"`
	synthesized  bool
}

type anthropicBlockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior"`
}

// bindThinking asks the API to drop replayed thinking whose signature is bound
// to a different prefix, as resumed or compacted history can shift it.
func (r *anthropicRequest) bindThinking() {
	if r.Thinking != nil && r.Thinking.Type == "disabled" {
		r.Thinking.BlockBinding = nil
		return
	}
	if replaysThinking(r.Messages) {
		if r.Thinking == nil {
			r.Thinking = &anthropicThinkingConfig{Type: "adaptive", synthesized: true}
		} else if r.Thinking.Type == "" {
			r.Thinking.Type = "adaptive"
			r.Thinking.synthesized = true
		}
		r.Thinking.BlockBinding = &anthropicBlockBinding{PrefixMismatchBehavior: "drop_block"}
		return
	}
	if r.Thinking != nil {
		r.Thinking.BlockBinding = nil
		if r.Thinking.Type == "" || r.Thinking.synthesized {
			r.Thinking = nil
		}
	}
}
func replaysThinking(messages []anthropicMessage) bool {
	for _, msg := range messages {
		for _, block := range msg.Content {
			if block.Type == "thinking" || block.Type == "redacted_thinking" {
				return true
			}
		}
	}
	return false
}

type anthropicOutputConfig struct {
	Effort string `json:"effort"`
}

type anthropicMessage struct {
	Role    string             `json:"role"`
	Content []anthropicContent `json:"content"`
}

type anthropicContent struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   any            `json:"content,omitempty"`
	// Source is an image block's data.
	Source *anthropicImageSource `json:"source,omitempty"`
	// CacheControl ends a cached prefix at this block.
	CacheControl *CacheControl `json:"cache_control,omitempty"`
	raw          json.RawMessage
}

// Keep the complete native block, including empty thinking and unknown fields.
// Signed thinking is bound to the original assistant content and block order.
func (c *anthropicContent) UnmarshalJSON(data []byte) error {
	type plain anthropicContent
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*c = anthropicContent(decoded)
	c.raw = append(json.RawMessage(nil), data...)
	return nil
}

func (c anthropicContent) MarshalJSON() ([]byte, error) {
	if len(c.raw) > 0 {
		return c.raw, nil
	}
	type plain anthropicContent
	return json.Marshal(plain(c))
}

const anthropicContentFormat = "anthropic-content-v1"

type anthropicTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"input_schema"`
}

type anthropicToolChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

type anthropicResponse struct {
	ID         string             `json:"id"`
	Model      string             `json:"model"`
	Content    []anthropicContent `json:"content"`
	StopReason string             `json:"stop_reason,omitempty"`
	Usage      anthropicUsage     `json:"usage"`
}

type anthropicUsage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_input_tokens"`
	CacheWriteTokens int `json:"cache_creation_input_tokens"`
	CacheCreation    struct {
		OneHourTokens int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	OutputDetails struct {
		ThinkingTokens int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

func (a anthropicResponse) toChatResponse() (*ChatResponse, error) {
	var parts []string
	var toolCalls []ToolCall
	var hasThinking bool
	for _, c := range a.Content {
		switch c.Type {
		case "thinking", "redacted_thinking":
			hasThinking = true
		case "text":
			if strings.TrimSpace(c.Text) != "" {
				parts = append(parts, c.Text)
			}
		case "tool_use":
			payload, err := json.Marshal(c.Input)
			if err != nil {
				return nil, fmt.Errorf("marshal tool input: %w", err)
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:   c.ID,
				Type: "function",
				Function: FunctionCall{
					Name:      c.Name,
					Arguments: string(payload),
				},
			})
		}
	}

	content := strings.Join(parts, "\n")
	msg := Message{
		Role:      "assistant",
		Content:   content,
		ToolCalls: toolCalls,
	}
	if hasThinking {
		content, err := json.Marshal(a.Content)
		if err != nil {
			return nil, fmt.Errorf("preserve anthropic assistant content: %w", err)
		}
		msg.ReasoningDetails = []ReasoningDetail{{
			Type: "reasoning.encrypted", Format: anthropicContentFormat, Data: string(content),
		}}
	}
	finishReason := "stop"
	if a.StopReason == "tool_use" {
		finishReason = "tool_calls"
	} else if strings.TrimSpace(a.StopReason) != "" {
		finishReason = a.StopReason
	}

	usage := Usage{
		PromptTokens:       a.Usage.InputTokens + a.Usage.CacheReadTokens + a.Usage.CacheWriteTokens,
		CompletionTokens:   a.Usage.OutputTokens,
		CacheWriteTokens:   a.Usage.CacheWriteTokens,
		CacheWrite1hTokens: a.Usage.CacheCreation.OneHourTokens,
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	if a.Usage.CacheReadTokens > 0 {
		usage.PromptTokensDetails = &PromptTokensDetails{CachedTokens: a.Usage.CacheReadTokens}
	}
	if a.Usage.OutputDetails.ThinkingTokens > 0 {
		usage.CompletionTokenDetails = &CompletionTokenDetails{ReasoningTokens: a.Usage.OutputDetails.ThinkingTokens}
	}
	return &ChatResponse{
		ID:    a.ID,
		Model: "anthropic/" + a.Model,
		Choices: []Choice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: finishReason,
			},
		},
		Usage:             usage,
		ExecutionIdentity: observedExecutionIdentity(a.ID, a.Model, nil),
	}, nil
}

func toAnthropicTools(rawTools []map[string]any) []anthropicTool {
	tools := make([]anthropicTool, 0, len(rawTools))
	for _, raw := range rawTools {
		function, _ := raw["function"].(map[string]any)
		name, _ := function["name"].(string)
		description, _ := function["description"].(string)
		schema := function["parameters"]
		if strings.TrimSpace(name) == "" {
			continue
		}
		tools = append(tools, anthropicTool{
			Name:        name,
			Description: description,
			InputSchema: schema,
		})
	}
	return tools
}

func toAnthropicToolChoice(choice string) *anthropicToolChoice {
	choice = strings.TrimSpace(choice)
	switch choice {
	case "", "auto":
		return &anthropicToolChoice{Type: "auto"}
	case "required":
		return &anthropicToolChoice{Type: "any"}
	default:
		return &anthropicToolChoice{Type: "tool", Name: choice}
	}
}

func anthropicMessageContent(msg Message) ([]anthropicContent, error) {
	if msg.Role == "assistant" {
		for _, detail := range msg.ReasoningDetails {
			if detail.Format == anthropicContentFormat {
				var content []anthropicContent
				if err := json.Unmarshal([]byte(detail.Data), &content); err != nil {
					return nil, fmt.Errorf("restore anthropic assistant content: %w", err)
				}
				return content, nil
			}
		}
	}
	content := anthropicTextBlocks(msg.Content)
	for _, call := range msg.ToolCalls {
		input := map[string]any{}
		if strings.TrimSpace(call.Function.Arguments) != "" {
			if err := json.Unmarshal([]byte(call.Function.Arguments), &input); err != nil {
				input = map[string]any{"raw": call.Function.Arguments}
			}
		}
		content = append(content, anthropicContent{
			Type:  "tool_use",
			ID:    call.ID,
			Name:  call.Function.Name,
			Input: input,
		})
	}
	return content, nil
}

func anthropicTextBlocks(content any) []anthropicContent {
	if parts, ok := content.([]ContentPart); ok && (contentHasCacheControl(parts) || contentHasImage(parts)) {
		// Keep each part its own block so images reach the model and a cache
		// breakpoint ends exactly where the stable prefix ends.
		var blocks []anthropicContent
		for _, part := range parts {
			var block anthropicContent
			switch {
			case part.ImageURL != nil && part.ImageURL.URL != "":
				block = anthropicContent{Type: "image", Source: anthropicImageSourceFor(part.ImageURL.URL)}
			case (part.Type == "" || part.Type == "text") && part.Text != "":
				block = anthropicContent{Type: "text", Text: part.Text}
			default:
				continue
			}
			if part.CacheControl != nil {
				control := *part.CacheControl
				block.CacheControl = &control
			}
			blocks = append(blocks, block)
		}
		return blocks
	}
	text := strings.TrimSpace(messageContentToText(content))
	if text == "" {
		return nil
	}
	return []anthropicContent{{Type: "text", Text: text}}
}

func toStreamDelta(msg Message) MessageDelta {
	delta := MessageDelta{
		Role:             msg.Role,
		Content:          messageContentToText(msg.Content),
		Reasoning:        msg.Reasoning,
		ReasoningDetails: msg.ReasoningDetails,
	}
	if len(msg.ToolCalls) == 0 {
		return delta
	}
	delta.ToolCalls = make([]ToolCallDelta, 0, len(msg.ToolCalls))
	for i, call := range msg.ToolCalls {
		delta.ToolCalls = append(delta.ToolCalls, ToolCallDelta{
			Index: i,
			ID:    call.ID,
			Type:  call.Type,
			Function: &FunctionCallDelta{
				Name:      call.Function.Name,
				Arguments: call.Function.Arguments,
			},
		})
	}
	return delta
}

// anthropicImageSource is the source of an Anthropic image block: base64
// data with its media type, or a URL.
type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

// anthropicImageSourceFor turns an image_url (a data: URL or a web URL) into
// an Anthropic image source.
func anthropicImageSourceFor(url string) *anthropicImageSource {
	if rest, ok := strings.CutPrefix(url, "data:"); ok {
		if meta, data, ok := strings.Cut(rest, ","); ok {
			if mediaType, ok := strings.CutSuffix(meta, ";base64"); ok {
				return &anthropicImageSource{Type: "base64", MediaType: mediaType, Data: data}
			}
		}
	}
	return &anthropicImageSource{Type: "url", URL: url}
}

func contentHasImage(parts []ContentPart) bool {
	for _, part := range parts {
		if part.ImageURL != nil && part.ImageURL.URL != "" {
			return true
		}
	}
	return false
}

// systemReminder marks harness text that arrives mid-conversation.
func systemReminder(text string) string {
	return "<system-reminder>\n" + text + "\n</system-reminder>"
}

// appendAnthropicUserBlock adds block to a trailing user message, or starts
// one, keeping user and assistant turns alternating.
func appendAnthropicUserBlock(messages []anthropicMessage, block anthropicContent) []anthropicMessage {
	if n := len(messages); n > 0 && messages[n-1].Role == "user" {
		messages[n-1].Content = append(messages[n-1].Content, block)
		return messages
	}
	return append(messages, anthropicMessage{Role: "user", Content: []anthropicContent{block}})
}
