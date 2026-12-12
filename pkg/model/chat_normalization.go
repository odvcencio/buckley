package model

import (
	"encoding/json"
	"fmt"
	"strings"

	"m31labs.dev/buckley/pkg/toolargs"
)

const (
	missingToolResultContent = "Tool call did not return a result."
	noResultContent          = "No result"
)

type pendingToolCall struct {
	id   string
	name string
}

type providerTransformOptions struct {
	PreserveReasoningMessages bool
}

func normalizeProviderChatRequest(req ChatRequest, providerID string) ChatRequest {
	return normalizeProviderChatRequestWithOptions(req, providerID, providerTransformOptions{})
}

func normalizeProviderChatRequestWithOptions(req ChatRequest, providerID string, opts providerTransformOptions) ChatRequest {
	req.Messages = normalizeChatMessagesWithOptions(req.Messages, providerID, req.Model, opts)
	req.Reasoning = NormalizeReasoningConfig(req.Reasoning)
	if needsNoopToolForHistory(req, providerID) {
		req.Tools = []map[string]any{noopToolDefinition()}
		if strings.TrimSpace(req.ToolChoice) == "" {
			req.ToolChoice = "auto"
		}
	}
	if len(req.Tools) == 0 {
		req.ToolChoice = ""
	}
	return req
}

// NormalizeReasoningConfig keeps provider wire requests on one reasoning
// dialect: effort-based reasoning wins over a token budget when both are
// present, while token-budget-only callers keep their budget.
func NormalizeReasoningConfig(reasoning *ReasoningConfig) *ReasoningConfig {
	if reasoning == nil {
		return nil
	}
	normalized := *reasoning
	normalized.Effort = strings.ToLower(strings.TrimSpace(normalized.Effort))
	if normalized.Effort != "" {
		normalized.MaxTokens = 0
	}
	if normalized.Enabled != nil {
		enabled := *normalized.Enabled
		normalized.Enabled = &enabled
	}
	if normalized.Exclude != nil {
		exclude := *normalized.Exclude
		normalized.Exclude = &exclude
	}
	if normalized.Effort == "" && normalized.MaxTokens == 0 && normalized.Enabled == nil && normalized.Exclude == nil {
		return nil
	}
	return &normalized
}

func normalizeChatMessages(messages []Message, providerID, modelID string) []Message {
	return normalizeChatMessagesWithOptions(messages, providerID, modelID, providerTransformOptions{})
}

func normalizeChatMessagesWithOptions(messages []Message, providerID, modelID string, opts providerTransformOptions) []Message {
	if len(messages) == 0 {
		return nil
	}

	normalized := make([]Message, 0, len(messages))
	idMap := map[string]string{}
	seenIDs := map[string]uint64{}
	toolSeq := 0

	for _, msg := range messages {
		msg = cloneMessage(msg)
		msg.Role = strings.TrimSpace(msg.Role)

		switch msg.Role {
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				calls := make([]ToolCall, 0, len(msg.ToolCalls))
				for _, call := range msg.ToolCalls {
					call.Function.Name = strings.TrimSpace(call.Function.Name)
					if call.Function.Name == "" {
						continue
					}
					if strings.TrimSpace(call.Type) == "" {
						call.Type = "function"
					}
					if strings.TrimSpace(call.Function.Arguments) == "" {
						call.Function.Arguments = "{}"
					} else if !strings.HasPrefix(strings.TrimSpace(call.Function.Arguments), "{") || !json.Valid([]byte(call.Function.Arguments)) {
						if object, err := toolargs.NormalizeObject(call.Function.Arguments); err == nil {
							call.Function.Arguments = string(object)
						} else {
							// Only wrap request history; raw transcript and dispatch
							// arguments stay unchanged.
							wrapped, _ := json.Marshal(map[string]string{
								"_buckley_invalid_tool_arguments": call.Function.Arguments,
							})
							call.Function.Arguments = string(wrapped)
						}
					}

					toolSeq++
					originalID := strings.TrimSpace(call.ID)
					if originalID == "" {
						originalID = fmt.Sprintf("tool-%d", toolSeq)
					}
					call.ID = uniqueToolCallID(sanitizeToolCallID(originalID, providerID, modelID), seenIDs, providerID, modelID)
					idMap[originalID] = call.ID
					if strings.TrimSpace(msg.ToolCallID) != "" {
						idMap[msg.ToolCallID] = call.ID
					}
					calls = append(calls, call)
				}
				msg.ToolCalls = calls
			}
			if len(msg.ToolCalls) == 0 && messageContentEmpty(msg.Content) {
				if strings.TrimSpace(msg.Reasoning) == "" {
					continue
				}
				if !opts.PreserveReasoningMessages {
					msg.Content = msg.Reasoning
				}
			}
		case "tool":
			msg.ToolCallID = strings.TrimSpace(msg.ToolCallID)
			if mapped, ok := idMap[msg.ToolCallID]; ok {
				msg.ToolCallID = mapped
			} else if msg.ToolCallID != "" {
				msg.ToolCallID = sanitizeToolCallID(msg.ToolCallID, providerID, modelID)
			}
			if messageContentEmpty(msg.Content) {
				msg.Content = noResultContent
			}
		case "system", "user":
			if messageContentEmpty(msg.Content) {
				continue
			}
		default:
			if messageContentEmpty(msg.Content) && len(msg.ToolCalls) == 0 {
				continue
			}
		}

		if !preservesReasoningMessages(providerID, opts) {
			msg.Reasoning = ""
			msg.ReasoningDetails = nil
		}
		normalized = append(normalized, msg)
	}

	return repairToolMessageSequence(normalized)
}

func preservesReasoningMessages(providerID string, opts providerTransformOptions) bool {
	if opts.PreserveReasoningMessages {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "openrouter", "anthropic", "openai", "google":
		return true
	default:
		return false
	}
}

func cloneMessage(msg Message) Message {
	if len(msg.ToolCalls) > 0 {
		msg.ToolCalls = append([]ToolCall(nil), msg.ToolCalls...)
	}
	return msg
}

func messageContentEmpty(content any) bool {
	switch v := content.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []ContentPart:
		if len(v) == 0 {
			return true
		}
		for _, part := range v {
			if strings.TrimSpace(part.Type) != "text" {
				return false
			}
			if strings.TrimSpace(part.Text) != "" {
				return false
			}
		}
		return true
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

func sanitizeToolCallID(id, providerID, modelID string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		id = "tool"
	}

	switch {
	case isMistralLike(providerID, modelID):
		var b strings.Builder
		for _, r := range id {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			}
		}
		id = b.String()
		if id == "" {
			id = "toolcall"
		}
		if len(id) > 9 {
			id = id[:9]
		}
		for len(id) < 9 {
			id += "0"
		}
		return id
	case isAnthropicLike(providerID, modelID):
		var b strings.Builder
		for _, r := range id {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
				b.WriteRune(r)
				continue
			}
			b.WriteByte('_')
		}
		id = b.String()
		if strings.Trim(id, "_-") == "" {
			return "tool"
		}
		return id
	default:
		return id
	}
}

func uniqueToolCallID(id string, seen map[string]uint64, providerID, modelID string) string {
	if id == "" {
		id = sanitizeToolCallID("tool", providerID, modelID)
	}
	if seen[id] == 0 {
		seen[id] = 1
		return id
	}

	base := id
	if isMistralLike(providerID, modelID) {
		// Monotonic cursor under an impossible sanitized key; bounded by
		// len(seen)+1 probes (pigeonhole guarantees a free ID there).
		const seqKey = "\x00mistral-seq"
		const namespaceSize uint64 = 101559956668416 // 36^9
		for probes := 0; probes < len(seen)+1; probes++ {
			seq := seen[seqKey]
			if seq >= namespaceSize {
				panic("mistral tool call ID namespace exhausted")
			}
			seen[seqKey] = seq + 1
			candidate := mistralSeqID(seq)
			if seen[candidate] == 0 {
				seen[base]++
				seen[candidate] = 1
				return candidate
			}
		}
		panic("mistral tool call ID allocation invariant violated: no free ID within len(seen)+1 probes")
	}

	for {
		seen[base]++
		candidate := sanitizeToolCallID(fmt.Sprintf("%s_%d", base, seen[base]), providerID, modelID)
		if seen[candidate] == 0 {
			seen[candidate] = 1
			return candidate
		}
	}
}

// mistralSeqID encodes n as a nine-character, zero-padded base36 string
// using only ASCII alphanumerics, so it always passes Mistral sanitization
// unchanged at exactly nine characters.
func mistralSeqID(n uint64) string {
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	var buf [9]byte
	for i := 8; i >= 0; i-- {
		buf[i] = digits[n%36]
		n /= 36
	}
	return string(buf[:])
}

func isAnthropicLike(providerID, modelID string) bool {
	providerID = strings.ToLower(providerID)
	modelID = strings.ToLower(modelID)
	return strings.Contains(providerID, "anthropic") ||
		strings.Contains(modelID, "anthropic") ||
		strings.Contains(modelID, "claude")
}

func isMistralLike(providerID, modelID string) bool {
	providerID = strings.ToLower(providerID)
	modelID = strings.ToLower(modelID)
	return strings.Contains(providerID, "mistral") ||
		strings.Contains(modelID, "mistral") ||
		strings.Contains(modelID, "devstral")
}

func repairToolMessageSequence(messages []Message) []Message {
	if len(messages) == 0 {
		return nil
	}

	out := make([]Message, 0, len(messages))
	var pending []pendingToolCall
	var deferredSystems []Message
	flushPending := func() {
		out = appendMissingToolResults(out, pending)
		pending = nil
		out = append(out, deferredSystems...)
		deferredSystems = nil
	}

	for _, msg := range messages {
		if msg.Role == "system" && len(pending) > 0 {
			deferredSystems = append(deferredSystems, msg)
			continue
		}
		if msg.Role == "tool" {
			var matched pendingToolCall
			var ok bool
			pending, matched, ok = consumePendingToolCall(pending, msg.ToolCallID)
			if !ok {
				flushPending()
				if orphan := orphanToolResultMessage(msg); !messageContentEmpty(orphan.Content) {
					out = append(out, orphan)
				}
				continue
			}
			if msg.Name == "" {
				msg.Name = matched.name
			}
			out = append(out, msg)
			if len(pending) == 0 {
				flushPending()
			}
			continue
		}

		flushPending()

		out = append(out, msg)
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			pending = make([]pendingToolCall, 0, len(msg.ToolCalls))
			for _, call := range msg.ToolCalls {
				pending = append(pending, pendingToolCall{
					id:   call.ID,
					name: call.Function.Name,
				})
			}
		}
	}

	flushPending()
	return out
}

func consumePendingToolCall(pending []pendingToolCall, id string) ([]pendingToolCall, pendingToolCall, bool) {
	for i, call := range pending {
		if call.id == id {
			next := append(pending[:i:i], pending[i+1:]...)
			return next, call, true
		}
	}
	return pending, pendingToolCall{}, false
}

func appendMissingToolResults(messages []Message, pending []pendingToolCall) []Message {
	for _, call := range pending {
		if strings.TrimSpace(call.id) == "" {
			continue
		}
		messages = append(messages, Message{
			Role:       "tool",
			Content:    missingToolResultContent,
			ToolCallID: call.id,
			Name:       call.name,
		})
	}
	return messages
}

func orphanToolResultMessage(msg Message) Message {
	name := strings.TrimSpace(msg.Name)
	if name == "" {
		name = "unknown"
	}
	content := strings.TrimSpace(messageContentToText(msg.Content))
	if content == "" {
		content = noResultContent
	}
	if msg.ToolCallID != "" {
		content = fmt.Sprintf("Tool result from %s (%s) without a matching tool call: %s", name, msg.ToolCallID, content)
	} else {
		content = fmt.Sprintf("Tool result from %s without a matching tool call: %s", name, content)
	}
	return Message{Role: "user", Content: content}
}

func needsNoopToolForHistory(req ChatRequest, providerID string) bool {
	if len(req.Tools) > 0 {
		return false
	}
	if req.ToolsCatalogConfirmedUnavailable {
		return false
	}
	providerID = strings.ToLower(strings.TrimSpace(providerID))
	if providerID != "openai_compatible" && providerID != "litellm" {
		return false
	}
	return hasToolCallHistory(req.Messages)
}

func hasToolCallHistory(messages []Message) bool {
	for _, msg := range messages {
		if len(msg.ToolCalls) > 0 || msg.Role == "tool" {
			return true
		}
	}
	return false
}

func noopToolDefinition() map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "_noop",
			"description": "Do not call this tool. It exists only for provider compatibility.",
			"parameters": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}
