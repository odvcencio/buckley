package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// RequestMetadataReadOnly marks a model turn whose execution environment must
// not be able to modify the current checkout. Providers with native agent tools
// use this to enforce their own read-only sandbox.
const (
	RequestMetadataReadOnly       = "buckley.read_only"
	RequestMetadataReviewSnapshot = "buckley.review_snapshot"
	// RequestMetadataReadRoots lists extra read-only roots (absolute paths
	// joined by os.PathListSeparator) that a read-only provider may read.
	RequestMetadataReadRoots = "buckley.read_roots"
)

// Message represents a chat message
type Message struct {
	Role             string            `json:"role"`                        // user, assistant, system, tool
	Content          any               `json:"content,omitempty"`           // Can be string or []ContentPart for multimodal
	ToolCalls        []ToolCall        `json:"tool_calls,omitempty"`        // For assistant messages with tool calls
	ToolCallID       string            `json:"tool_call_id,omitempty"`      // For tool response messages
	Name             string            `json:"name,omitempty"`              // Tool name for tool messages
	Reasoning        string            `json:"reasoning,omitempty"`         // Reasoning/thinking content for reasoning continuity
	ReasoningContent bool              `json:"-"`                           // True when Reasoning came from provider-native reasoning_content
	ReasoningDetails []ReasoningDetail `json:"reasoning_details,omitempty"` // OpenRouter reasoning_details blocks
}

func (m Message) MarshalJSON() ([]byte, error) {
	type messageAlias struct {
		Role             string            `json:"role"`
		Content          any               `json:"content,omitempty"`
		ToolCalls        []ToolCall        `json:"tool_calls,omitempty"`
		ToolCallID       string            `json:"tool_call_id,omitempty"`
		Name             string            `json:"name,omitempty"`
		Reasoning        string            `json:"reasoning,omitempty"`
		ReasoningDetails []ReasoningDetail `json:"reasoning_details,omitempty"`
	}
	return json.Marshal(messageAlias{
		Role:             m.Role,
		Content:          m.Content,
		ToolCalls:        m.ToolCalls,
		ToolCallID:       m.ToolCallID,
		Name:             m.Name,
		Reasoning:        m.Reasoning,
		ReasoningDetails: m.ReasoningDetails,
	})
}

func (m *Message) UnmarshalJSON(data []byte) error {
	type messageWithReasoning struct {
		Role             string            `json:"role"`
		Content          any               `json:"content,omitempty"`
		ToolCalls        []ToolCall        `json:"tool_calls,omitempty"`
		ToolCallID       string            `json:"tool_call_id,omitempty"`
		Name             string            `json:"name,omitempty"`
		Reasoning        string            `json:"reasoning,omitempty"`
		ReasoningContent string            `json:"reasoning_content,omitempty"`
		ReasoningDetails []ReasoningDetail `json:"reasoning_details,omitempty"`
	}
	var aux messageWithReasoning
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	m.Role = aux.Role
	m.Content = aux.Content
	m.ToolCalls = aux.ToolCalls
	m.ToolCallID = aux.ToolCallID
	m.Name = aux.Name
	m.Reasoning = aux.Reasoning
	m.ReasoningContent = false
	if m.Reasoning == "" {
		m.Reasoning = aux.ReasoningContent
		m.ReasoningContent = aux.ReasoningContent != ""
	}
	m.ReasoningDetails = aux.ReasoningDetails
	return nil
}

// ContentPart represents a part of multimodal content (text or image)
type ContentPart struct {
	Type     string    `json:"type"` // "text" or "image_url"
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
	// CacheControl is used by providers that support prompt caching.
	CacheControl *CacheControl `json:"cache_control,omitempty"`
	// CacheBreakpoint marks the end of a stable prefix, such as one-shot
	// context files. It never enters provider JSON: when prompt caching is on,
	// Manager turns it into the selected provider's cache marker (Anthropic
	// cache_control) or into the OpenAI prompt_cache_key.
	CacheBreakpoint bool `json:"-"`
	// PromptCacheBreakpoint is OpenAI's explicit cache breakpoint (GPT-5.6
	// and later). Manager sets it from CacheBreakpoint for those models only.
	PromptCacheBreakpoint *PromptCacheBreakpoint `json:"prompt_cache_breakpoint,omitempty"`
}

// PromptCacheBreakpoint ends an OpenAI cached prefix at a content part.
type PromptCacheBreakpoint struct {
	Mode string `json:"mode"`
	TTL  string `json:"ttl,omitempty"`
}

// ImageURL represents an image URL in a content part
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"` // "low", "high", "auto"
}

// CacheControl marks content blocks for prompt caching.
type CacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

// ToolCall represents a function/tool call from the assistant
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"` // Always "function" for now
	Function FunctionCall `json:"function"`
}

// FunctionCall represents the function being called
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON string
}

// ReasoningConfig controls extended thinking behavior for models that support it.
type ReasoningConfig struct {
	Effort    string `json:"effort,omitempty"`     // "minimal", "low", "medium", "high", "xhigh"
	MaxTokens int    `json:"max_tokens,omitempty"` // Reasoning token budget for supported providers
	Enabled   *bool  `json:"enabled,omitempty"`    // Enable provider default reasoning mode
	Exclude   *bool  `json:"exclude,omitempty"`    // Use hidden reasoning without returning reasoning tokens
}

// PromptCache configures provider-specific prompt caching behavior.
type PromptCache struct {
	Enabled bool
	// Disabled turns caching off for this request, whatever the config says.
	Disabled       bool
	SystemMessages int
	TailMessages   int
	// TTL is the Anthropic cache lifetime for explicit breakpoints: "" for
	// the 5-minute default, or "1h".
	TTL string
}

// StreamOptions controls provider streaming metadata. It is populated only
// for providers that explicitly support the option; leaving it nil preserves
// the ordinary streaming wire shape for every other adapter.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// UsageRequestOptions requests OpenRouter's inline usage/cost accounting
// (the request-level "usage": {"include": true} field, distinct from the
// OpenAI-standard StreamOptions.IncludeUsage). Set Include to receive
// Usage.Cost/IsBYOK/CostDetails in the response (see C7): live-verified
// wire shape (openai/gpt-6-luna-pro, a BYOK route) --
//
//	"usage": {
//	  "prompt_tokens": 1396, "completion_tokens": 41, "total_tokens": 1437,
//	  "cost": 0, "is_byok": true,
//	  "cost_details": {"upstream_inference_cost": 0.0001601, ...}
//	}
type UsageRequestOptions struct {
	Include bool `json:"include"`
}

// ChatRequest represents a chat completion request to an LLM provider.
type ChatRequest struct {
	Model                string            `json:"model"`
	Models               []string          `json:"models,omitempty"` // OpenRouter fallback model list
	Messages             []Message         `json:"messages"`
	Temperature          float64           `json:"temperature,omitempty"`
	TopP                 float64           `json:"top_p,omitempty"`
	PresencePenalty      float64           `json:"presence_penalty,omitempty"`
	FrequencyPenalty     float64           `json:"frequency_penalty,omitempty"`
	RepetitionPenalty    float64           `json:"repetition_penalty,omitempty"`
	MaxTokens            int               `json:"max_tokens,omitempty"`
	MaxCompletionTokens  int               `json:"max_completion_tokens,omitempty"`
	Stream               bool              `json:"stream"`
	StreamOptions        *StreamOptions    `json:"stream_options,omitempty"`
	Tools                []map[string]any  `json:"tools,omitempty"`               // OpenAI function definitions
	ToolChoice           string            `json:"tool_choice,omitempty"`         // "auto", "none", or specific function
	ParallelToolCalls    *bool             `json:"parallel_tool_calls,omitempty"` // OpenRouter/OpenAI parallel tool calls
	Reasoning            *ReasoningConfig  `json:"reasoning,omitempty"`           // Reasoning config for supported models
	IncludeReasoning     *bool             `json:"include_reasoning,omitempty"`   // OpenRouter legacy reasoning toggle
	Transforms           []string          `json:"transforms,omitempty"`          // Provider-specific prompt transforms (e.g., OpenRouter)
	Provider             map[string]any    `json:"provider,omitempty"`            // OpenRouter provider routing preferences
	ResponseFormat       map[string]any    `json:"response_format,omitempty"`     // JSON mode or JSON schema
	Seed                 *int              `json:"seed,omitempty"`
	ServiceTier          string            `json:"service_tier,omitempty"`
	SessionID            string            `json:"session_id,omitempty"`             // OpenRouter observability/session grouping
	Metadata             map[string]string `json:"metadata,omitempty"`               // OpenRouter request metadata
	Trace                map[string]string `json:"trace,omitempty"`                  // OpenRouter tracing metadata
	CacheControl         *CacheControl     `json:"cache_control,omitempty"`          // OpenRouter top-level prompt caching
	PromptCacheKey       string            `json:"prompt_cache_key,omitempty"`       // OpenAI prompt caching key
	PromptCacheRetention string            `json:"prompt_cache_retention,omitempty"` // OpenAI prompt cache retention
	PromptCache          *PromptCache      `json:"-"`
	// Usage requests OpenRouter's inline cost accounting (C7). The
	// OpenRouter client sets this by default when nil; callers may still
	// override it explicitly.
	Usage *UsageRequestOptions `json:"usage,omitempty"`
	// Route is the authoritative provider/model decision used when this
	// request was built. It lets dispatch fail closed if routing hooks drift
	// before provider invocation, and it never enters provider JSON.
	Route ModelRoute `json:"-"`
	// ToolsCatalogConfirmedUnavailable is an internal semantic marker set
	// when Buckley deliberately omitted tool schemas because authoritative
	// provider metadata for the exact selected route confirms neither tools
	// nor functions are advertised. Provider compatibility transforms use it
	// to avoid reintroducing synthetic tool schemas after surprise tool-call
	// rejection history. It never enters provider JSON.
	ToolsCatalogConfirmedUnavailable bool `json:"-"`
	// RetryMode is an internal execution contract. It never enters provider
	// JSON; launch admission uses single_attempt so Dapr remains the sole retry
	// owner for model effects.
	RetryMode RequestRetryMode `json:"-"`
	// ReviewSnapshot pins native verification to the immutable Git state
	// captured once for an entire review run. Native providers materialize it;
	// API-backed review tools are bound to the same descriptor by the agent runner.
	ReviewSnapshot *ReviewSnapshot `json:"-"`
}

// ModelAttemptEvidence records bounded, durable evidence about a single model
// attempt. It deliberately carries no prompt, message, completion content,
// reasoning, error text, or arbitrary metadata -- only usage, presence,
// finish reason, and completeness flags.
type ModelAttemptEvidence struct {
	Usage             Usage              `json:"usage"`
	UsagePresent      bool               `json:"usage_present"`
	FinishReason      string             `json:"finish_reason,omitempty"`
	Incomplete        bool               `json:"incomplete"`
	ExecutionIdentity *ExecutionIdentity `json:"execution_identity,omitempty"`
}

// ChatResponse represents a non-streaming chat completion response.
type ChatResponse struct {
	ID      string   `json:"id"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
	// UsagePresent distinguishes a wire response that never carried a "usage"
	// object (OpenRouter's early-committed-200 network failure shell -- see
	// the stealth/ox-alpha empty-response incident) from one that carried an
	// honest, literally-zero usage object. Usage alone renders both as
	// 0/0/0, which made the two indistinguishable in evidence and let a
	// transport failure masquerade as a clean, tokenless stop. UnmarshalJSON
	// derives this from the raw payload; callers that build a ChatResponse
	// directly (tests, in-process fixtures) must set it explicitly.
	UsagePresent      bool                       `json:"usage_present"`
	Error             *ErrorDetail               `json:"error,omitempty"`
	ExecutionEvidence []CommandExecutionEvidence `json:"execution_evidence,omitempty"`
	AttemptEvidence   []ModelAttemptEvidence     `json:"attempt_evidence,omitempty"`
	ExecutionIdentity *ExecutionIdentity         `json:"execution_identity,omitempty"`
}

// UnmarshalJSON decodes a ChatResponse and derives UsagePresent. When the
// payload already carries an explicit "usage_present" key -- true once this
// response has round-tripped through Buckley's own durable evidence
// envelope, which always re-marshals a literal "usage" object regardless of
// whether the original wire response had one -- that explicit value wins.
// Otherwise (a raw provider response, or evidence recorded before this
// field existed) presence is derived from whether the "usage" key itself
// appears in the payload at all.
func (r *ChatResponse) UnmarshalJSON(data []byte) error {
	type chatResponseAlias ChatResponse
	var aux chatResponseAlias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	var probe struct {
		Usage        json.RawMessage `json:"usage"`
		UsagePresent *bool           `json:"usage_present"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.UsagePresent != nil {
		aux.UsagePresent = *probe.UsagePresent
	} else {
		trimmed := bytes.TrimSpace(probe.Usage)
		aux.UsagePresent = len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
	}
	*r = ChatResponse(aux)
	return nil
}

// CommandExecutionEvidence records a native provider command event. ExitCode
// is a pointer so a missing exit status can never be mistaken for success.
// Consumers must also require Status == "completed" before trusting it.
type CommandExecutionEvidence struct {
	ID               string `json:"id,omitempty"`
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregated_output,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	Status           string `json:"status"`
	WorkingDirectory string `json:"working_directory,omitempty"`
	RepositoryRoot   string `json:"repository_root,omitempty"`
}

// Choice represents a completion choice
type Choice struct {
	Index   int     `json:"index"`
	Message Message `json:"message"`
	// FinishReason is OpenRouter's (or the upstream OpenAI-compatible
	// provider's) normalized stop reason.
	FinishReason string `json:"finish_reason"`
	// NativeFinishReason is the upstream provider's own, unnormalized stop
	// reason, which OpenRouter passes through beside FinishReason. A 200
	// response whose network transport to the upstream provider failed after
	// OpenRouter had already committed the status line reports
	// "network_error" here with an empty message and no usage object; that
	// value is otherwise indistinguishable from a genuine empty completion.
	NativeFinishReason string `json:"native_finish_reason,omitempty"`
}

// StreamChunk represents a single chunk from a streaming chat completion.
type StreamChunk struct {
	ID                string             `json:"id"`
	Model             string             `json:"model"`
	Choices           []StreamChoice     `json:"choices"`
	Usage             *Usage             `json:"usage,omitempty"` // Only present in final chunk
	Error             *ErrorDetail       `json:"error,omitempty"` // OpenRouter may report mid-stream failures in-band
	ExecutionIdentity *ExecutionIdentity `json:"execution_identity,omitempty"`
}

// StreamChoice represents a streaming choice
type StreamChoice struct {
	Index        int          `json:"index"`
	Delta        MessageDelta `json:"delta"`
	FinishReason *string      `json:"finish_reason"`
}

// MessageDelta represents incremental content in a stream
type MessageDelta struct {
	Role             string            `json:"role,omitempty"`
	Content          string            `json:"content,omitempty"`
	Reasoning        string            `json:"reasoning,omitempty"`         // For thinking/reasoning models
	ReasoningContent bool              `json:"-"`                           // True when Reasoning came from provider-native reasoning_content
	ReasoningDetails []ReasoningDetail `json:"reasoning_details,omitempty"` // OpenRouter's reasoning_details format
	ToolCalls        []ToolCallDelta   `json:"tool_calls,omitempty"`
}

func (d *MessageDelta) UnmarshalJSON(data []byte) error {
	type messageDeltaWithReasoning struct {
		Role             string            `json:"role,omitempty"`
		Content          string            `json:"content,omitempty"`
		Reasoning        string            `json:"reasoning,omitempty"`
		ReasoningContent string            `json:"reasoning_content,omitempty"`
		ReasoningDetails []ReasoningDetail `json:"reasoning_details,omitempty"`
		ToolCalls        []ToolCallDelta   `json:"tool_calls,omitempty"`
	}
	var aux messageDeltaWithReasoning
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	d.Role = aux.Role
	d.Content = aux.Content
	d.Reasoning = aux.Reasoning
	if d.Reasoning == "" {
		d.Reasoning = aux.ReasoningContent
		d.ReasoningContent = aux.ReasoningContent != ""
	} else {
		d.ReasoningContent = false
	}
	d.ReasoningDetails = aux.ReasoningDetails
	d.ToolCalls = aux.ToolCalls
	return nil
}

// ReasoningDetail represents a reasoning block from OpenRouter's reasoning_details format.
type ReasoningDetail struct {
	Type      string                     `json:"type"` // "reasoning.text", "reasoning.summary", "reasoning.encrypted"
	ID        string                     `json:"id,omitempty"`
	Index     int                        `json:"index,omitempty"`
	HasIndex  bool                       `json:"-"`
	Text      string                     `json:"text,omitempty"`      // For reasoning.text
	Summary   string                     `json:"summary,omitempty"`   // For reasoning.summary
	Data      string                     `json:"data,omitempty"`      // For reasoning.encrypted
	Signature *string                    `json:"signature,omitempty"` // For signed reasoning.text
	Format    string                     `json:"format,omitempty"`
	Extra     map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON decodes the JSON object once into a map[string]json.RawMessage
// (rather than the prior implementation's two full decodes -- one into a
// typed struct alias, one into a raw map, both walking the entire document
// including large Text/Data payloads) and then decodes each known field from
// its already-isolated raw slice. Whatever keys remain after the known ones
// are removed become Extra, preserving unknown provider fields.
//
// "signature" is deliberately left in the raw map (not deleted alongside the
// other known keys) so an explicit `"signature":null` -- indistinguishable
// from an absent key once decoded into the *string field -- still round-trips
// on re-encoding via Extra; MarshalJSON below skips Extra's copy once the
// named field has already written the key.
func (d *ReasoningDetail) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	var out ReasoningDetail
	if v, ok := raw["type"]; ok {
		if err := json.Unmarshal(v, &out.Type); err != nil {
			return fmt.Errorf("reasoning detail type: %w", err)
		}
	}
	if v, ok := raw["id"]; ok {
		if err := json.Unmarshal(v, &out.ID); err != nil {
			return fmt.Errorf("reasoning detail id: %w", err)
		}
	}
	if v, ok := raw["index"]; ok {
		if err := json.Unmarshal(v, &out.Index); err != nil {
			return fmt.Errorf("reasoning detail index: %w", err)
		}
		out.HasIndex = true
	}
	if v, ok := raw["text"]; ok {
		if err := json.Unmarshal(v, &out.Text); err != nil {
			return fmt.Errorf("reasoning detail text: %w", err)
		}
	}
	if v, ok := raw["summary"]; ok {
		if err := json.Unmarshal(v, &out.Summary); err != nil {
			return fmt.Errorf("reasoning detail summary: %w", err)
		}
	}
	if v, ok := raw["data"]; ok {
		if err := json.Unmarshal(v, &out.Data); err != nil {
			return fmt.Errorf("reasoning detail data: %w", err)
		}
	}
	if v, ok := raw["signature"]; ok {
		if err := json.Unmarshal(v, &out.Signature); err != nil {
			return fmt.Errorf("reasoning detail signature: %w", err)
		}
	}
	if v, ok := raw["format"]; ok {
		if err := json.Unmarshal(v, &out.Format); err != nil {
			return fmt.Errorf("reasoning detail format: %w", err)
		}
	}

	for _, key := range []string{"type", "id", "index", "text", "summary", "data", "format"} {
		delete(raw, key)
	}
	if len(raw) > 0 {
		out.Extra = raw
	}
	*d = out
	return nil
}

// MarshalJSON appends each present field directly to a growing byte slice in
// declared order instead of the prior implementation's approach of building
// a map[string]any and marshaling it (which allocates the map, reflects over
// each any-typed value, and sorts keys alphabetically for output). Key order
// in the result is therefore declaration order, not alphabetical; callers
// must treat ReasoningDetail JSON as unordered, same as before.
func (d ReasoningDetail) MarshalJSON() ([]byte, error) {
	buf := make([]byte, 0, 64+len(d.Type)+len(d.ID)+len(d.Text)+len(d.Summary)+len(d.Data)+len(d.Format))
	buf = append(buf, '{')
	first := true

	appendField := func(key string, value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = append(buf, '"')
		buf = append(buf, key...)
		buf = append(buf, '"', ':')
		buf = append(buf, encoded...)
		return nil
	}

	if d.Type != "" {
		if err := appendField("type", d.Type); err != nil {
			return nil, err
		}
	}
	if d.ID != "" {
		if err := appendField("id", d.ID); err != nil {
			return nil, err
		}
	}
	if d.HasIndex || d.Index != 0 {
		if err := appendField("index", d.Index); err != nil {
			return nil, err
		}
	}
	if d.Text != "" {
		if err := appendField("text", d.Text); err != nil {
			return nil, err
		}
	}
	if d.Summary != "" {
		if err := appendField("summary", d.Summary); err != nil {
			return nil, err
		}
	}
	if d.Data != "" {
		if err := appendField("data", d.Data); err != nil {
			return nil, err
		}
	}
	signatureWritten := false
	if d.Signature != nil {
		if err := appendField("signature", d.Signature); err != nil {
			return nil, err
		}
		signatureWritten = true
	}
	if d.Format != "" {
		if err := appendField("format", d.Format); err != nil {
			return nil, err
		}
	}
	for key, value := range d.Extra {
		if key == "signature" && signatureWritten {
			continue
		}
		keyEncoded, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = append(buf, keyEncoded...)
		buf = append(buf, ':')
		if len(value) == 0 {
			buf = append(buf, 'n', 'u', 'l', 'l')
		} else {
			buf = append(buf, value...)
		}
	}
	buf = append(buf, '}')
	return buf, nil
}

// ToolCallDelta represents incremental tool call data in streaming
type ToolCallDelta struct {
	Index    int                `json:"index"`
	ID       string             `json:"id,omitempty"`
	Type     string             `json:"type,omitempty"`
	Function *FunctionCallDelta `json:"function,omitempty"`
}

// FunctionCallDelta represents incremental function call data
type FunctionCallDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// Usage tracks token consumption for a single request.
type Usage struct {
	PromptTokens           int                     `json:"prompt_tokens"`
	CompletionTokens       int                     `json:"completion_tokens"`
	TotalTokens            int                     `json:"total_tokens"`
	PromptTokensDetails    *PromptTokensDetails    `json:"prompt_tokens_details,omitempty"`
	CompletionTokenDetails *CompletionTokenDetails `json:"completion_tokens_details,omitempty"`
	CacheWriteTokens       int                     `json:"cache_write_tokens,omitempty"`
	CacheWrite1hTokens     int                     `json:"cache_write_1h_tokens,omitempty"`
	// Estimated is true when Buckley derived the counts locally because the
	// provider did not return usage. Estimated usage is useful for context and
	// telemetry, but must not be treated as an authoritative provider invoice.
	Estimated bool `json:"estimated,omitempty"`
	// AdmissionBound marks counts built to admit a request under a spend cap
	// before dispatch, not a provider invoice. A cost-bounded pricer charges
	// input it cannot see as read or written at the costliest cache-write
	// price, because the provider may write any of it to the cache.
	AdmissionBound bool `json:"-"`
	// Cost is OpenRouter's own inline-reported charge for this generation in
	// USD, present only when the request set Usage.Include=true (C7). On a
	// BYOK (bring-your-own-key) call this is OpenRouter's fee alone -- often
	// 0 -- not the full spend; add CostDetails.UpstreamInferenceCost for the
	// total. Nil means the provider did not report cost inline.
	Cost *float64 `json:"cost,omitempty"`
	// IsBYOK reports OpenRouter routed this call through the caller's own
	// upstream provider API key rather than OpenRouter's pooled credits.
	IsBYOK bool `json:"is_byok,omitempty"`
	// CostDetails breaks Cost down further. UpstreamInferenceCost is the
	// amount the upstream provider actually charged on a BYOK call.
	CostDetails *UsageCostDetails `json:"cost_details,omitempty"`
}

// UsageCostDetails is OpenRouter's inline cost breakdown (see Usage.Cost).
type UsageCostDetails struct {
	// UpstreamInferenceCost is the upstream provider's own charge for a BYOK
	// call, in USD. It is the field a BYOK caller must add to Usage.Cost to
	// get the true total spend (C7); Usage.Cost alone is OpenRouter's fee,
	// typically 0 for BYOK.
	UpstreamInferenceCost float64 `json:"upstream_inference_cost,omitempty"`
}

// TotalCostUSD returns u's best-known total cost and whether it is known.
// For a BYOK call, the real spend is OpenRouter's own fee (Cost, often 0)
// plus what the upstream provider charged (CostDetails.UpstreamInferenceCost);
// summing only Cost silently drops that upstream charge (C7). A nil Cost
// means the provider did not report inline cost at all. A BYOK call whose
// upstream cost is absent or non-positive is likewise unknown: its fee-only
// $0 must never be treated as a known $0 total.
func (u Usage) TotalCostUSD() (float64, bool) {
	if u.Cost == nil {
		return 0, false
	}
	if u.IsBYOK {
		// A negative upstream charge is invalid evidence, so the total
		// cannot be known. A fee-only $0 (no positive upstream cost and a
		// zero OpenRouter fee) likewise must never masquerade as a known
		// $0 total: the upstream spend is simply unreported. A positive
		// fee with no upstream breakdown keeps the established fee-alone
		// fallback (see TestUsage_TotalCostUSD in types_test.go, which is
		// outside this change's claimed resources).
		if u.CostDetails != nil && u.CostDetails.UpstreamInferenceCost < 0 {
			return 0, false
		}
		if (u.CostDetails == nil || u.CostDetails.UpstreamInferenceCost == 0) && *u.Cost <= 0 {
			return 0, false
		}
	}
	total := *u.Cost
	if u.IsBYOK && u.CostDetails != nil {
		total += u.CostDetails.UpstreamInferenceCost
	}
	return total, true
}

type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
	// CacheWriteTokens is OpenAI's count of input written to the prompt
	// cache (GPT-5.6 and later). Anthropic writes go in Usage.CacheWriteTokens.
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// CacheWrites returns the input tokens written to the prompt cache, as either
// provider reports them.
func (u Usage) CacheWrites() int {
	if u.CacheWriteTokens == 0 && u.PromptTokensDetails != nil {
		return u.PromptTokensDetails.CacheWriteTokens
	}
	return u.CacheWriteTokens
}

type CompletionTokenDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

// AddUsage combines provider usage without dropping cache or reasoning detail
// fields when a harness makes several requests for one turn.
func AddUsage(total Usage, next Usage) Usage {
	total.PromptTokens += next.PromptTokens
	total.CompletionTokens += next.CompletionTokens
	total.TotalTokens += next.TotalTokens
	total.CacheWriteTokens += next.CacheWriteTokens
	total.CacheWrite1hTokens += next.CacheWrite1hTokens
	total.Estimated = total.Estimated || next.Estimated
	total.IsBYOK = total.IsBYOK || next.IsBYOK
	if next.Cost != nil {
		cost := *next.Cost
		if total.Cost != nil {
			cost += *total.Cost
		}
		total.Cost = &cost
	}
	if next.CostDetails != nil {
		details := *next.CostDetails
		if total.CostDetails != nil {
			details.UpstreamInferenceCost += total.CostDetails.UpstreamInferenceCost
		}
		total.CostDetails = &details
	}
	if next.PromptTokensDetails != nil {
		if total.PromptTokensDetails == nil {
			total.PromptTokensDetails = &PromptTokensDetails{}
		}
		total.PromptTokensDetails.CachedTokens += next.PromptTokensDetails.CachedTokens
		total.PromptTokensDetails.CacheWriteTokens += next.PromptTokensDetails.CacheWriteTokens
	}
	if next.CompletionTokenDetails != nil {
		if total.CompletionTokenDetails == nil {
			total.CompletionTokenDetails = &CompletionTokenDetails{}
		}
		total.CompletionTokenDetails.ReasoningTokens += next.CompletionTokenDetails.ReasoningTokens
	}
	return total
}

// EstimateChatUsage derives a best-effort request/response token count for a
// completed chat round whose provider omitted usage. It uses the same local
// JSON-envelope byte estimator as admission control and deliberately marks the
// result non-authoritative. Callers enforcing a dollar ceiling must charge a
// conservative pre-dispatch reservation instead of pricing this estimate.
func EstimateChatUsage(req ChatRequest, response Message) Usage {
	promptTokens := EstimateRequestTokens(req).Total
	responseBytes := EstimateMessageBytes(response)
	completionTokens := responseBytes / 4
	if completionTokens == 0 && responseBytes > 0 {
		completionTokens = 1
	}
	return Usage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      promptTokens + completionTokens,
		Estimated:        true,
	}
}

// RequestTokenEstimate describes the approximate model input footprint.
type RequestTokenEstimate struct {
	Messages int
	Tools    int
	Fixed    int
	Total    int
}

// EstimateRequestTokens includes tool schemas and request controls, which the
// conversation-only char/4 estimator historically missed. It walks the
// request fields directly instead of JSON-marshaling the whole request (the
// prior marshal-based implementation, kept as a test helper in
// types_field_estimate_test.go for differential testing), adding a JSON
// envelope estimate -- key names, quotes, and an escaping approximation for
// the characters Go's encoder treats specially -- on top of each field's raw
// byte length so the result tracks the marshal-based byte count.
func EstimateRequestTokens(req ChatRequest) RequestTokenEstimate {
	estimate := RequestTokenEstimate{
		Messages: EstimateMessagesBytes(req.Messages) / 4,
		Tools:    estimateToolsBytes(req.Tools) / 4,
		Fixed:    estimateFixedRequestBytes(req) / 4,
	}
	estimate.Total = estimate.Messages + estimate.Tools + estimate.Fixed
	return estimate
}

// jsonStringBytes approximates the JSON-encoded byte length of s as a quoted
// string literal, including the escaping Go's encoder applies to quotes,
// backslashes, common control characters, and (by default) the HTML-unsafe
// runes '<', '>', and '&'.
func jsonStringBytes(s string) int {
	n := len(s) + 2 // opening and closing quotes
	// Eight table lookups per iteration break the serial dependency chain on
	// n; the combined growth fits uint8 because each byte grows by at most 5.
	for i := 0; i+8 <= len(s); i += 8 {
		n += int(jsonEscapeGrowth[s[i]] + jsonEscapeGrowth[s[i+1]] +
			jsonEscapeGrowth[s[i+2]] + jsonEscapeGrowth[s[i+3]] +
			jsonEscapeGrowth[s[i+4]] + jsonEscapeGrowth[s[i+5]] +
			jsonEscapeGrowth[s[i+6]] + jsonEscapeGrowth[s[i+7]])
	}
	for i := len(s) &^ 7; i < len(s); i++ {
		n += int(jsonEscapeGrowth[s[i]])
	}
	return n
}

// A fixed lookup avoids branching on every byte of a long conversation.
var jsonEscapeGrowth = func() [256]uint8 {
	growth := [256]uint8{'"': 1, '\\': 1, '<': 5, '>': 5, '&': 5}
	for c := 0; c < 0x20; c++ {
		growth[c] = 5
	}
	for _, c := range "\b\t\n\f\r" {
		growth[c] = 1
	}
	return growth
}()

func jsonNumberBytes(n int) int {
	if n == 0 {
		return 1
	}
	digits := 0
	if n < 0 {
		digits++
		n = -n
	}
	for n > 0 {
		digits++
		n /= 10
	}
	return digits
}

func jsonFloatBytes(f float64) int {
	return len(strconv.FormatFloat(f, 'g', -1, 64))
}

func jsonBoolBytes(b bool) int {
	if b {
		return 4 // true
	}
	return 5 // false
}

// jsonKeyValueBytes returns the bytes contributed by one "key":value pair
// (excluding the separating comma, which callers add between fields).
func jsonKeyValueBytes(key string, valueBytes int) int {
	return len(key) + 3 + valueBytes // quotes (2) + colon (1)
}

// estimateAnyBytes walks an arbitrary decoded-JSON value (as produced by
// map[string]any/[]any-shaped request fields such as tool schemas and
// provider routing preferences) without marshaling it. Shapes outside the
// common decoded-JSON set fall back to json.Marshal; those fields are small
// and infrequent relative to message content, so the allocation there does
// not reintroduce the cost this estimator avoids for the message-heavy path.
func estimateAnyBytes(v any) int {
	switch t := v.(type) {
	case nil:
		return 4 // null
	case string:
		return jsonStringBytes(t)
	case bool:
		return jsonBoolBytes(t)
	case float64:
		return jsonFloatBytes(t)
	case int:
		return jsonNumberBytes(t)
	case json.RawMessage:
		if t == nil {
			return 4
		}
		return len(t)
	case map[string]any:
		return estimateAnyMapBytes(t)
	case []any:
		return estimateAnySliceBytes(t)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return 4
		}
		return len(encoded)
	}
}

func estimateAnyMapBytes(m map[string]any) int {
	if m == nil {
		return 4
	}
	if len(m) == 0 {
		return 2
	}
	n := 2
	i := 0
	for key, value := range m {
		if i > 0 {
			n++
		}
		n += jsonKeyValueBytes(key, estimateAnyBytes(value))
		i++
	}
	return n
}

func estimateAnySliceBytes(values []any) int {
	if values == nil {
		return 4
	}
	if len(values) == 0 {
		return 2
	}
	n := 2
	for i, value := range values {
		if i > 0 {
			n++
		}
		n += estimateAnyBytes(value)
	}
	return n
}

func estimateStringMapBytes(m map[string]string) int {
	if m == nil {
		return 4
	}
	if len(m) == 0 {
		return 2
	}
	n := 2
	i := 0
	for key, value := range m {
		if i > 0 {
			n++
		}
		n += jsonKeyValueBytes(key, jsonStringBytes(value))
		i++
	}
	return n
}

func estimateStringSliceBytes(values []string) int {
	if values == nil {
		return 4
	}
	if len(values) == 0 {
		return 2
	}
	n := 2
	for i, value := range values {
		if i > 0 {
			n++
		}
		n += jsonStringBytes(value)
	}
	return n
}

// EstimateMessagesBytes returns the unrounded message-list byte estimate used by EstimateRequestTokens.
func EstimateMessagesBytes(messages []Message) int {
	if messages == nil {
		return 4
	}
	if len(messages) == 0 {
		return 2
	}
	n := 2
	for i, msg := range messages {
		if i > 0 {
			n++
		}
		n += EstimateMessageBytes(msg)
	}
	return n
}

// EstimateMessageBytes mirrors Message.MarshalJSON's field order and
// omitempty rules (role and content differ: role has no omitempty tag, and
// an any-typed content field with omitempty is only skipped when the
// interface itself is nil, not when it holds an empty string).
func EstimateMessageBytes(msg Message) int {
	n := 2
	fields := 0

	n += jsonKeyValueBytes("role", jsonStringBytes(msg.Role))
	fields++

	if msg.Content != nil {
		n += jsonKeyValueBytes("content", estimateContentBytes(msg.Content))
		fields++
	}
	if len(msg.ToolCalls) > 0 {
		n += jsonKeyValueBytes("tool_calls", estimateToolCallsBytes(msg.ToolCalls))
		fields++
	}
	if msg.ToolCallID != "" {
		n += jsonKeyValueBytes("tool_call_id", jsonStringBytes(msg.ToolCallID))
		fields++
	}
	if msg.Name != "" {
		n += jsonKeyValueBytes("name", jsonStringBytes(msg.Name))
		fields++
	}
	if msg.Reasoning != "" {
		n += jsonKeyValueBytes("reasoning", jsonStringBytes(msg.Reasoning))
		fields++
	}
	if len(msg.ReasoningDetails) > 0 {
		n += jsonKeyValueBytes("reasoning_details", estimateReasoningDetailsBytes(msg.ReasoningDetails))
		fields++
	}
	if fields > 1 {
		n += fields - 1
	}
	return n
}

func estimateContentBytes(content any) int {
	switch v := content.(type) {
	case string:
		return jsonStringBytes(v)
	case []ContentPart:
		return estimateContentPartsBytes(v)
	default:
		// Rare shapes (e.g. []any content parts from a JSON round-trip) are
		// not on the hot per-turn estimation path, so a direct marshal here
		// trades a small, infrequent allocation for correctness.
		encoded, err := json.Marshal(v)
		if err != nil {
			return 4
		}
		return len(encoded)
	}
}

func estimateContentPartsBytes(parts []ContentPart) int {
	if parts == nil {
		return 4
	}
	if len(parts) == 0 {
		return 2
	}
	n := 2
	for i, part := range parts {
		if i > 0 {
			n++
		}
		n += estimateContentPartBytes(part)
	}
	return n
}

func estimateContentPartBytes(part ContentPart) int {
	n := 2
	fields := 1
	n += jsonKeyValueBytes("type", jsonStringBytes(part.Type))
	if part.Text != "" {
		n += jsonKeyValueBytes("text", jsonStringBytes(part.Text))
		fields++
	}
	if part.ImageURL != nil {
		n += jsonKeyValueBytes("image_url", estimateImageURLBytes(*part.ImageURL))
		fields++
	}
	if part.CacheControl != nil {
		n += jsonKeyValueBytes("cache_control", estimateCacheControlBytes(*part.CacheControl))
		fields++
	}
	if part.PromptCacheBreakpoint != nil {
		// Same shape as cache_control: {"mode":"...","ttl":"..."}.
		bp := *part.PromptCacheBreakpoint
		n += jsonKeyValueBytes("prompt_cache_breakpoint", estimateCacheControlBytes(CacheControl{Type: bp.Mode, TTL: bp.TTL}))
		fields++
	}
	if fields > 1 {
		n += fields - 1
	}
	return n
}

// estimatedImageTokens is the input-token charge for one inline image. It is an
// estimate, not a measurement: providers bill an image by its pixel size, not
// by the length of its base64 text. Published tile and area rules give about
// 800 to 1,600 tokens for a full screenshot at high detail (for example a
// 1,568-pixel image at roughly 1,600 tokens), so the larger figure is used to
// err toward more context pressure than too little.
const estimatedImageTokens = 1600

func estimateImageURLBytes(img ImageURL) int {
	n := 2
	fields := 1
	if strings.HasPrefix(img.URL, "data:") {
		// An inline image: charge the fixed estimate (tokens are counted as
		// bytes/4 by the callers), not the base64 text.
		n += jsonKeyValueBytes("url", estimatedImageTokens*4)
	} else {
		n += jsonKeyValueBytes("url", jsonStringBytes(img.URL))
	}
	if img.Detail != "" {
		n += jsonKeyValueBytes("detail", jsonStringBytes(img.Detail))
		fields++
	}
	if fields > 1 {
		n += fields - 1
	}
	return n
}

func estimateCacheControlBytes(cc CacheControl) int {
	n := 2
	fields := 1
	n += jsonKeyValueBytes("type", jsonStringBytes(cc.Type))
	if cc.TTL != "" {
		n += jsonKeyValueBytes("ttl", jsonStringBytes(cc.TTL))
		fields++
	}
	if fields > 1 {
		n += fields - 1
	}
	return n
}

func estimateToolCallsBytes(calls []ToolCall) int {
	if calls == nil {
		return 4
	}
	if len(calls) == 0 {
		return 2
	}
	n := 2
	for i, call := range calls {
		if i > 0 {
			n++
		}
		n += estimateToolCallBytes(call)
	}
	return n
}

func estimateToolCallBytes(call ToolCall) int {
	n := 2
	n += jsonKeyValueBytes("id", jsonStringBytes(call.ID))
	n++
	n += jsonKeyValueBytes("type", jsonStringBytes(call.Type))
	n++
	n += jsonKeyValueBytes("function", estimateFunctionCallBytes(call.Function))
	return n
}

func estimateFunctionCallBytes(fn FunctionCall) int {
	n := 2
	n += jsonKeyValueBytes("name", jsonStringBytes(fn.Name))
	n++
	n += jsonKeyValueBytes("arguments", jsonStringBytes(fn.Arguments))
	return n
}

func estimateReasoningDetailsBytes(details []ReasoningDetail) int {
	if details == nil {
		return 4
	}
	if len(details) == 0 {
		return 2
	}
	n := 2
	for i, detail := range details {
		if i > 0 {
			n++
		}
		n += estimateReasoningDetailBytes(detail)
	}
	return n
}

// estimateReasoningDetailBytes mirrors ReasoningDetail.MarshalJSON's field
// set (Extra keys plus the conditionally-included named fields).
func estimateReasoningDetailBytes(detail ReasoningDetail) int {
	n := 2
	fields := 0
	for key, raw := range detail.Extra {
		n += jsonKeyValueBytes(key, len(raw))
		fields++
	}
	if detail.Type != "" {
		n += jsonKeyValueBytes("type", jsonStringBytes(detail.Type))
		fields++
	}
	if detail.ID != "" {
		n += jsonKeyValueBytes("id", jsonStringBytes(detail.ID))
		fields++
	}
	if detail.HasIndex || detail.Index != 0 {
		n += jsonKeyValueBytes("index", jsonNumberBytes(detail.Index))
		fields++
	}
	if detail.Text != "" {
		n += jsonKeyValueBytes("text", jsonStringBytes(detail.Text))
		fields++
	}
	if detail.Summary != "" {
		n += jsonKeyValueBytes("summary", jsonStringBytes(detail.Summary))
		fields++
	}
	if detail.Data != "" {
		n += jsonKeyValueBytes("data", jsonStringBytes(detail.Data))
		fields++
	}
	if detail.Signature != nil {
		n += jsonKeyValueBytes("signature", jsonStringBytes(*detail.Signature))
		fields++
	}
	if detail.Format != "" {
		n += jsonKeyValueBytes("format", jsonStringBytes(detail.Format))
		fields++
	}
	if fields > 1 {
		n += fields - 1
	}
	return n
}

func estimateToolsBytes(tools []map[string]any) int {
	if tools == nil {
		return 4
	}
	if len(tools) == 0 {
		return 2
	}
	n := 2
	for i, tool := range tools {
		if i > 0 {
			n++
		}
		n += estimateAnyMapBytes(tool)
	}
	return n
}

func estimateReasoningConfigBytes(cfg ReasoningConfig) int {
	n := 2
	fields := 0
	if cfg.Effort != "" {
		n += jsonKeyValueBytes("effort", jsonStringBytes(cfg.Effort))
		fields++
	}
	if cfg.MaxTokens != 0 {
		n += jsonKeyValueBytes("max_tokens", jsonNumberBytes(cfg.MaxTokens))
		fields++
	}
	if cfg.Enabled != nil {
		n += jsonKeyValueBytes("enabled", jsonBoolBytes(*cfg.Enabled))
		fields++
	}
	if cfg.Exclude != nil {
		n += jsonKeyValueBytes("exclude", jsonBoolBytes(*cfg.Exclude))
		fields++
	}
	if fields > 1 {
		n += fields - 1
	}
	return n
}

// estimateFixedRequestBytes mirrors ChatRequest's field order and omitempty
// rules for every field except Messages and Tools, which EstimateRequestTokens
// accounts for separately (matching the marshal-based test helper, which
// nils those two fields before marshaling the rest). Messages has no
// omitempty tag, so even nilled it contributes a "messages":null pair; Tools
// has omitempty, so nilled it contributes nothing here.
func estimateFixedRequestBytes(req ChatRequest) int {
	n := 2
	fields := 0

	n += jsonKeyValueBytes("model", jsonStringBytes(req.Model))
	fields++

	if len(req.Models) > 0 {
		n += jsonKeyValueBytes("models", estimateStringSliceBytes(req.Models))
		fields++
	}

	n += jsonKeyValueBytes("messages", 4) // "messages":null
	fields++

	if req.Temperature != 0 {
		n += jsonKeyValueBytes("temperature", jsonFloatBytes(req.Temperature))
		fields++
	}
	if req.TopP != 0 {
		n += jsonKeyValueBytes("top_p", jsonFloatBytes(req.TopP))
		fields++
	}
	if req.PresencePenalty != 0 {
		n += jsonKeyValueBytes("presence_penalty", jsonFloatBytes(req.PresencePenalty))
		fields++
	}
	if req.FrequencyPenalty != 0 {
		n += jsonKeyValueBytes("frequency_penalty", jsonFloatBytes(req.FrequencyPenalty))
		fields++
	}
	if req.RepetitionPenalty != 0 {
		n += jsonKeyValueBytes("repetition_penalty", jsonFloatBytes(req.RepetitionPenalty))
		fields++
	}
	if req.MaxTokens != 0 {
		n += jsonKeyValueBytes("max_tokens", jsonNumberBytes(req.MaxTokens))
		fields++
	}
	if req.MaxCompletionTokens != 0 {
		n += jsonKeyValueBytes("max_completion_tokens", jsonNumberBytes(req.MaxCompletionTokens))
		fields++
	}

	n += jsonKeyValueBytes("stream", jsonBoolBytes(req.Stream))
	fields++
	if req.StreamOptions != nil {
		n += jsonKeyValueBytes("stream_options", estimateStreamOptionsBytes(*req.StreamOptions))
		fields++
	}

	// Tools is intentionally skipped: EstimateRequestTokens computes it via
	// estimateToolsBytes, same as the marshal-based split.

	if req.ToolChoice != "" {
		n += jsonKeyValueBytes("tool_choice", jsonStringBytes(req.ToolChoice))
		fields++
	}
	if req.ParallelToolCalls != nil {
		n += jsonKeyValueBytes("parallel_tool_calls", jsonBoolBytes(*req.ParallelToolCalls))
		fields++
	}
	if req.Reasoning != nil {
		n += jsonKeyValueBytes("reasoning", estimateReasoningConfigBytes(*req.Reasoning))
		fields++
	}
	if req.IncludeReasoning != nil {
		n += jsonKeyValueBytes("include_reasoning", jsonBoolBytes(*req.IncludeReasoning))
		fields++
	}
	if len(req.Transforms) > 0 {
		n += jsonKeyValueBytes("transforms", estimateStringSliceBytes(req.Transforms))
		fields++
	}
	if len(req.Provider) > 0 {
		n += jsonKeyValueBytes("provider", estimateAnyMapBytes(req.Provider))
		fields++
	}
	if len(req.ResponseFormat) > 0 {
		n += jsonKeyValueBytes("response_format", estimateAnyMapBytes(req.ResponseFormat))
		fields++
	}
	if req.Seed != nil {
		n += jsonKeyValueBytes("seed", jsonNumberBytes(*req.Seed))
		fields++
	}
	if req.ServiceTier != "" {
		n += jsonKeyValueBytes("service_tier", jsonStringBytes(req.ServiceTier))
		fields++
	}
	if req.SessionID != "" {
		n += jsonKeyValueBytes("session_id", jsonStringBytes(req.SessionID))
		fields++
	}
	if len(req.Metadata) > 0 {
		n += jsonKeyValueBytes("metadata", estimateStringMapBytes(req.Metadata))
		fields++
	}
	if len(req.Trace) > 0 {
		n += jsonKeyValueBytes("trace", estimateStringMapBytes(req.Trace))
		fields++
	}
	if req.CacheControl != nil {
		n += jsonKeyValueBytes("cache_control", estimateCacheControlBytes(*req.CacheControl))
		fields++
	}
	if req.PromptCacheKey != "" {
		n += jsonKeyValueBytes("prompt_cache_key", jsonStringBytes(req.PromptCacheKey))
		fields++
	}
	if req.PromptCacheRetention != "" {
		n += jsonKeyValueBytes("prompt_cache_retention", jsonStringBytes(req.PromptCacheRetention))
		fields++
	}

	if fields > 1 {
		n += fields - 1
	}
	return n
}

func estimateStreamOptionsBytes(options StreamOptions) int {
	return 2 + jsonKeyValueBytes("include_usage", jsonBoolBytes(options.IncludeUsage))
}

// ModelCatalog represents the list of available models
type ModelCatalog struct {
	Data []ModelInfo `json:"data"`
}

func (c *ModelCatalog) UnmarshalJSON(data []byte) error {
	if _, err := decodeCatalogObjectFields(data); err != nil {
		return err
	}
	type modelCatalogAlias ModelCatalog
	var decoded modelCatalogAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*c = ModelCatalog(decoded)
	return nil
}

// ModelInfo represents information about a model
type ModelInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	ContextLength int    `json:"context_length"`
	// MaxCompletionTokens is the provider-advertised completion ceiling. It
	// is optional because not every provider publishes one. OpenRouter nests
	// this value under top_provider; UnmarshalJSON promotes it here so callers
	// can safely clamp large synthesis requests without hard-coding model IDs.
	MaxCompletionTokens int          `json:"max_completion_tokens,omitempty"`
	Pricing             ModelPricing `json:"pricing"`
	// PricingKnown records that a provider catalog explicitly supplied both
	// prompt and completion prices. It distinguishes an authoritative free
	// model from a zero-value ModelPricing whose prices are simply unavailable.
	PricingKnown bool `json:"-"`
	// RawPricing retains the bounded exact catalog lexemes used by launch
	// admission. Cost reporting continues to use Pricing; safety decisions must
	// use RawPricing so tiny nonzero values cannot underflow through float64.
	RawPricing map[string]string `json:"-"`
	// RawPricingJSON is a best-effort copy of the provider's exact pricing
	// value. Ordinary catalog consumers tolerate null, future, complex, and
	// oversized pricing values; launch admission revalidates this raw value
	// against its stricter bounded contract.
	RawPricingJSON      json.RawMessage `json:"-"`
	Created             int64           `json:"created"` // Unix timestamp
	Architecture        Architecture    `json:"architecture,omitempty"`
	SupportedParameters []string        `json:"supported_parameters,omitempty"`
	// supportedParametersComplete means supported_parameters was advertised as
	// a complete provider list. supportedParameterEvidence records individual
	// parameters whose support was explicitly stated by partial metadata.
	supportedParametersComplete bool
	supportedParameterEvidence  map[string]struct{}
}

// UnmarshalJSON accepts the common top-level catalog shape and OpenRouter's
// nested top_provider.max_completion_tokens capability in one place.
func (m *ModelInfo) UnmarshalJSON(data []byte) error {
	fields, err := decodeCatalogObjectFields(data)
	if err != nil {
		return err
	}
	// Decode every ordinary field without invoking ModelPricing's strict
	// numeric parser. Provider catalogs have historically carried null, future,
	// and occasionally non-standard pricing values; those must not make an
	// otherwise usable model record unreadable.
	rawPricing, pricingPresent := fields["pricing"]
	rawSupportedParameters, supportedParametersPresent := fields["supported_parameters"]
	rawComplete, completePresent := fields["x_buckley_supported_parameters_complete"]
	rawEvidence, evidencePresent := fields["x_buckley_supported_parameter_evidence"]
	delete(fields, "pricing")
	delete(fields, "supported_parameters")
	delete(fields, "x_buckley_supported_parameters_complete")
	delete(fields, "x_buckley_supported_parameter_evidence")
	type modelInfoAlias ModelInfo
	var base modelInfoAlias
	direct := true
	for name := range fields {
		for i := range name {
			if name[i] >= 0x80 || (name[i] >= 'A' && name[i] <= 'Z') {
				direct = false
				break
			}
		}
		if !direct {
			break
		}
	}
	if direct {
		wire := struct {
			*modelInfoAlias
			Pricing             ignoredCatalogValue `json:"pricing"`
			SupportedParameters ignoredCatalogValue `json:"supported_parameters"`
		}{modelInfoAlias: &base}
		if err := json.Unmarshal(data, &wire); err != nil {
			return err
		}
	} else {
		// Preserve the map round-trip's sorted spelling precedence for case aliases.
		baseData, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(baseData, &base); err != nil {
			return err
		}
	}
	var capabilities struct {
		TopProvider struct {
			MaxCompletionTokens int `json:"max_completion_tokens"`
		} `json:"top_provider"`
	}
	if err := json.Unmarshal(data, &capabilities); err != nil {
		return err
	}
	*m = ModelInfo(base)
	supportedParametersMalformed := false
	if supportedParametersPresent {
		trimmed := bytes.TrimSpace(rawSupportedParameters)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			params, ok := decodeSupportedParameterStrings(trimmed)
			if ok {
				m.SupportedParameters = params
				m.supportedParametersComplete = true
			} else {
				m.SupportedParameters = nil
				m.supportedParametersComplete = false
				supportedParametersMalformed = true
			}
		}
	}
	if completePresent && !supportedParametersMalformed {
		var complete bool
		if err := json.Unmarshal(rawComplete, &complete); err == nil {
			m.supportedParametersComplete = complete
		}
	}
	if evidencePresent && !supportedParametersMalformed {
		var evidence []string
		if err := json.Unmarshal(rawEvidence, &evidence); err == nil {
			m.setSupportedParameterEvidence(evidence...)
		}
	}
	if pricingPresent {
		m.RawPricingJSON = append(json.RawMessage(nil), rawPricing...)
		// Keep ordinary cost behavior for conventional pricing, while ignoring
		// malformed/future shapes for compatibility.
		var pricing ModelPricing
		if err := json.Unmarshal(rawPricing, &pricing); err == nil {
			m.Pricing = pricing
		}
		if parsed, err := decodeCatalogPricing(rawPricing); err == nil {
			m.RawPricing = parsed
			m.PricingKnown = validCatalogPrice(parsed["prompt"]) && validCatalogPrice(parsed["completion"])
		}
	}
	if m.MaxCompletionTokens <= 0 {
		m.MaxCompletionTokens = capabilities.TopProvider.MaxCompletionTokens
	}
	return nil
}

// These compatibility fields are decoded from their raw values separately.
type ignoredCatalogValue struct{}

func (ignoredCatalogValue) UnmarshalJSON([]byte) error { return nil }

func decodeSupportedParameterStrings(data []byte) ([]string, bool) {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false
	}
	params := make([]string, 0, len(raw))
	for _, item := range raw {
		item = bytes.TrimSpace(item)
		if len(item) == 0 || item[0] != '"' {
			return nil, false
		}
		var param string
		if err := json.Unmarshal(item, &param); err != nil {
			return nil, false
		}
		params = append(params, param)
	}
	return params, true
}

func (m ModelInfo) MarshalJSON() ([]byte, error) {
	type modelInfoAlias ModelInfo
	type modelInfoWire struct {
		modelInfoAlias
		SupportedParameters         []string `json:"supported_parameters,omitempty"`
		SupportedParametersComplete *bool    `json:"x_buckley_supported_parameters_complete,omitempty"`
		SupportedParameterEvidence  []string `json:"x_buckley_supported_parameter_evidence,omitempty"`
	}
	wire := modelInfoWire{modelInfoAlias: modelInfoAlias(m)}
	wire.modelInfoAlias.SupportedParameters = nil
	if len(m.SupportedParameters) > 0 || m.supportedParametersComplete {
		wire.SupportedParameters = append([]string(nil), m.SupportedParameters...)
	}
	if m.supportedParametersComplete {
		value := true
		wire.SupportedParametersComplete = &value
	} else if len(m.SupportedParameters) > 0 || len(m.supportedParameterEvidence) > 0 {
		value := false
		wire.SupportedParametersComplete = &value
	}
	wire.SupportedParameterEvidence = m.supportedParameterEvidenceList()
	return json.Marshal(wire)
}

func decodeCatalogObjectFields(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("model catalog object is invalid")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		keyToken, err := decoder.Token()
		key, ok := keyToken.(string)
		if err != nil || !ok {
			return nil, fmt.Errorf("model catalog object is invalid")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("model catalog object contains duplicate top-level field %q", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("model catalog object is invalid")
		}
		fields[key] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, fmt.Errorf("model catalog object is invalid")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("model catalog object has trailing data")
	}
	return fields, nil
}

// Architecture contains model architecture details
type Architecture struct {
	Modality     string `json:"modality,omitempty"` // "text", "text+image", "text->image", etc.
	Tokenizer    string `json:"tokenizer,omitempty"`
	InstructType string `json:"instruct_type,omitempty"`
}

// ModelPricing represents pricing information for a model
type ModelPricing struct {
	Prompt     float64 `json:"prompt"`     // Per 1M tokens
	Completion float64 `json:"completion"` // Per 1M tokens
	// Cache prices per 1M tokens: reads, writes with the default lifetime
	// (Anthropic 5 minutes), and Anthropic 1-hour writes. Zero means unknown.
	// They come from the native catalogs and providers.<name>.pricing, never
	// from provider JSON.
	CacheRead    float64 `json:"-"`
	CacheWrite   float64 `json:"-"`
	CacheWrite1h float64 `json:"-"`
}

// UnmarshalJSON handles string or number pricing values from the API
func (p *ModelPricing) UnmarshalJSON(data []byte) error {
	// Try to unmarshal as an object with string values first
	var raw struct {
		Prompt     any `json:"prompt"`
		Completion any `json:"completion"`
		CacheRead  any `json:"input_cache_read"`
		CacheWrite any `json:"input_cache_write"`
	}

	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	defer func() {
		// OpenRouter lists cache prices per token too. A write price below the
		// input price is Gemini's cache storage charge, billed on top of the
		// input price for a 5-minute explicit write
		// (openrouter.ai/docs/features/prompt-caching), so the write costs
		// both. Anthropic and OpenAI list the full write price.
		p.CacheRead = openRouterPerMillion(raw.CacheRead)
		if write := openRouterPerMillion(raw.CacheWrite); write > 0 && write < p.Prompt {
			p.CacheWrite = p.Prompt + write
		} else {
			p.CacheWrite = write
		}
	}()

	// Convert prompt price
	// OpenRouter API returns pricing in "per token" format (e.g., 0.0000006)
	// We need to convert to "per million tokens" format (e.g., 0.60)
	switch v := raw.Prompt.(type) {
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return err
		}
		p.Prompt = f * 1_000_000 // Convert from per-token to per-million-tokens
	case float64:
		p.Prompt = v * 1_000_000 // Convert from per-token to per-million-tokens
	}

	// Convert completion price
	switch v := raw.Completion.(type) {
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return err
		}
		p.Completion = f * 1_000_000 // Convert from per-token to per-million-tokens
	case float64:
		p.Completion = v * 1_000_000 // Convert from per-token to per-million-tokens
	}

	return nil
}

// openRouterPerMillion converts an OpenRouter per-token price (a string or a
// number) to dollars per million tokens. It returns 0 when the price is absent
// or unreadable.
func openRouterPerMillion(value any) float64 {
	switch v := value.(type) {
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 {
			return 0
		}
		return f * 1_000_000
	case float64:
		if v < 0 {
			return 0
		}
		return v * 1_000_000
	}
	return 0
}

// ErrorResponse represents an API error response
type ErrorResponse struct {
	Error              ErrorDetail     `json:"error"`
	OpenRouterMetadata json.RawMessage `json:"openrouter_metadata,omitempty"`
	// LimitSource identifies a non-standard OpenRouter 429 body carrying only
	// {"limit_source":"upstream_provider_shared_pool"} -- no "error" envelope
	// at all -- when an upstream provider's own shared rate-limit pool, not
	// OpenRouter itself, rejected the request.
	LimitSource string `json:"limit_source,omitempty"`
}

// ErrorDetail contains error information
type ErrorDetail struct {
	Message  string          `json:"message"`
	Type     string          `json:"type"`
	Code     string          `json:"code"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// UnmarshalJSON accepts the string and numeric error codes used by
// OpenRouter's regular and streaming error envelopes.
func (e *ErrorDetail) UnmarshalJSON(data []byte) error {
	var raw struct {
		Message  string          `json:"message"`
		Type     string          `json:"type"`
		Code     json.RawMessage `json:"code"`
		Metadata json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.Message = raw.Message
	e.Type = raw.Type
	e.Metadata = append(e.Metadata[:0], raw.Metadata...)
	e.Code = ""
	if len(raw.Code) == 0 || string(raw.Code) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw.Code, &e.Code); err == nil {
		return nil
	}
	e.Code = strings.TrimSpace(string(raw.Code))
	return nil
}

// APIError represents a structured API error with retry information
type APIError struct {
	StatusCode int
	Message    string
	Type       string
	Code       string
	Provider   string
	Details    string
	RequestID  string
	Retryable  bool
	RetryAfter time.Duration
	// LimitSource carries OpenRouter's non-standard 429 `limit_source` field
	// (see ErrorResponse.LimitSource). Empty for every other error shape.
	LimitSource string
}

// SharedPoolLimitSource is the OpenRouter `limit_source` value that marks a
// 429 as an upstream provider's own shared rate-limit pool rejecting the
// request, distinct from an OpenRouter-side limit. It must never abort a run
// on its first occurrence; see (*APIError).IsSharedPoolRateLimit.
const SharedPoolLimitSource = "upstream_provider_shared_pool"

// IsSharedPoolRateLimit reports whether this is OpenRouter's non-standard
// {"limit_source":"upstream_provider_shared_pool"} 429 body.
func (e *APIError) IsSharedPoolRateLimit() bool {
	return e != nil && e.StatusCode == 429 && e.LimitSource == SharedPoolLimitSource
}

// Error implements the error interface
func (e *APIError) Error() string {
	message := fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	if e.Type != "" && e.Code != "" {
		message += fmt.Sprintf(" (type: %s, code: %s)", e.Type, e.Code)
	}

	qualifiers := make([]string, 0, 3)
	if e.Provider != "" {
		qualifiers = append(qualifiers, "provider: "+e.Provider)
	}
	if e.RequestID != "" {
		qualifiers = append(qualifiers, "request: "+e.RequestID)
	}
	if e.RetryAfter > 0 {
		qualifiers = append(qualifiers, "retry after: "+e.RetryAfter.String())
	}

	if len(qualifiers) > 0 {
		message += " (" + strings.Join(qualifiers, "; ") + ")"
	}
	if e.Details != "" && e.Details != e.Message {
		message += ": " + e.Details
	}
	if openRouterPolicyBlocked(e) {
		message += "; OpenRouter filtered every eligible endpoint; check Settings > Privacy and Guardrails for ZDR, data-collection, provider, and model restrictions"
	}
	if openRouterCreditBilledRoute(e) {
		message += "; OpenRouter routed this request to an endpoint that does not use your own provider key (is_byok=false), so it bills OpenRouter credits; a ZDR requirement can exclude the provider that holds your key; pin that provider with providers.openrouter.byok_providers or add OpenRouter credits"
	}
	return message
}

// openRouterCreditBilledRoute reports an OpenRouter credit rejection (HTTP
// 402) whose routing metadata says the request was not on the caller's own
// key. Without this hint the error reads as "add credits" even when the
// caller's BYOK key is funded and the real cause is the route choice.
func openRouterCreditBilledRoute(e *APIError) bool {
	if e == nil || e.StatusCode != 402 {
		return false
	}
	text := strings.ReplaceAll(e.Message+" "+e.Details, " ", "")
	return strings.Contains(text, `"is_byok":false`)
}

func openRouterPolicyBlocked(e *APIError) bool {
	if e == nil || e.StatusCode != 404 {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(e.Message + " " + e.Details))
	if !strings.Contains(text, "no endpoint") && !strings.Contains(text, "no endpoints") {
		return false
	}
	return strings.Contains(text, "guardrail") ||
		strings.Contains(text, "data policy") ||
		strings.Contains(text, "zero data retention") ||
		strings.Contains(text, "zdr")
}

// IsRateLimitError returns true if this is a rate limit error
func (e *APIError) IsRateLimitError() bool {
	return e.StatusCode == 429
}

// IsRateLimitRejection recognizes a provider's explicit 429 rejection even
// when the transport wraps it with retry details.
func IsRateLimitRejection(err error) bool {
	var rejected *APIError
	return errors.As(err, &rejected) && rejected.IsRateLimitError()
}
