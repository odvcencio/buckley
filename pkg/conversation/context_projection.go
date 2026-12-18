package conversation

import (
	"math"
	"slices"

	"m31labs.dev/buckley/pkg/model"
)

// ContextProjectionStats describes how durable conversation history was
// projected into one provider request. Projection never mutates stored history.
type ContextProjectionStats struct {
	ContextWindow   int
	BudgetTokens    int
	OriginalTokens  int
	ProjectedTokens int
	OriginalBytes   int
	ProjectedBytes  int
	MessagesBefore  int
	MessagesAfter   int
	Compacted       bool
	Emergency       bool
	Scale           float64

	// ToolResultsCompacted and ToolBytesCompacted describe selective dynamic
	// pruning of older completed tool results. The durable transcript is never
	// changed; these counts describe only this provider-facing projection.
	ToolResultsCompacted  int
	ToolBytesCompacted    int
	ReasoningBytesRemoved int
	HistoryCollapsed      bool

	// ContinuationActive is true when this projection pinned the prefix of
	// history an active provider continuation window represents (decision
	// 0001), suspending reasoning stripping and pruning for that prefix.
	ContinuationActive bool
	// ContinuationHit reports whether the provider continuation cursor's
	// represented prefix was still valid for this request (an incremental
	// request was sent) rather than reset (a full recompiled request). It is
	// only meaningful when ContinuationActive is true or a continuation
	// attempt was made; callers outside the continuation path leave it false.
	ContinuationHit bool
}

// ProjectModelMessagesForRequest preserves full history while it fits within
// the model's advertised context, then progressively compacts older evidence as
// pressure rises. scale is normally 1; callers may lower it for an emergency
// retry after a provider reports an unexpectedly smaller effective window.
func ProjectModelMessagesForRequest(messages []model.Message, req model.ChatRequest, contextWindow int, scale float64) ([]model.Message, ContextProjectionStats) {
	return ProjectModelMessagesForRequestPinned(messages, req, contextWindow, scale, 0)
}

// ProjectModelMessagesForRequestPinned behaves like ProjectModelMessagesForRequest,
// except every message before pinnedFromIndex is treated as the prefix an
// active provider continuation window already represents (decision 0001):
// the provider owns that prefix and the cursor fingerprints it, so
// projection and compaction leave it byte-identical and shape only the
// suffix. A pinnedFromIndex <= 0 disables the pin.
func ProjectModelMessagesForRequestPinned(messages []model.Message, req model.ChatRequest, contextWindow int, scale float64, pinnedFromIndex int) ([]model.Message, ContextProjectionStats) {
	scale = normalizedProjectionScale(scale)
	fullReq := req
	fullReq.Messages = messages
	originalEstimate := model.EstimateRequestTokens(fullReq)
	originalBytes := modelMessagesBytes(messages)
	stats := ContextProjectionStats{
		ContextWindow:      contextWindow,
		OriginalTokens:     originalEstimate.Total,
		ProjectedTokens:    originalEstimate.Total,
		OriginalBytes:      originalBytes,
		ProjectedBytes:     originalBytes,
		MessagesBefore:     len(messages),
		MessagesAfter:      len(messages),
		Emergency:          scale < 0.999,
		Scale:              scale,
		ContinuationActive: pinnedFromIndex > 0,
	}

	if contextWindow <= 0 {
		opts := DefaultEfficientContextOptions()
		opts.MaxBytes = maxProjectionInt(16*1024, int(float64(opts.MaxBytes)*scale))
		opts.PinnedFromIndex = pinnedFromIndex
		stats.BudgetTokens = opts.MaxBytes / 4
		projected := CompactModelMessages(messages, opts)
		req.Messages = projected
		stats.ProjectedTokens = model.EstimateRequestTokens(req).Total
		return finishProjectionStats(messages, projected, stats)
	}

	messageBudget, requestBudget := projectionTokenBudget(req, originalEstimate, contextWindow, scale)
	stats.BudgetTokens = messageBudget
	if originalEstimate.Messages <= messageBudget && originalEstimate.Total <= requestBudget {
		return cloneProjectionMessages(messages), stats
	}

	opts := adaptiveContextOptions(contextWindow, messageBudget, scale)
	opts.PinnedFromIndex = pinnedFromIndex
	requestOverhead := originalEstimate.Tools + originalEstimate.Fixed
	projected, tokens := packProjectionToRequestBudget(messages, requestBudget, requestOverhead, opts)
	stats.ProjectedTokens = tokens + requestOverhead
	return finishProjectionStats(messages, projected, stats)
}

// packProjectionToRequestBudget finds the least destructive byte budget whose
// exact request-token estimate fits. The old fixed 30% shrink loop could leave
// sizeable usable context empty after a successful retry. Searching the
// monotonic byte budget keeps as much durable evidence as the request allows.
func packProjectionToRequestBudget(messages []model.Message, requestBudget, requestOverhead int, opts EfficientContextOptions) ([]model.Message, int) {
	// Prepare the history once. Each mutable squeeze gets an independent
	// clone so earlier attempts cannot prune evidence from a later candidate
	// and the prepared history stays reusable.
	cache := make(toolArgumentCache)
	prepared, protectedExchanges, rootTaskIndex := prepareModelMessages(messages, opts)
	ensureProtected := func() {
		if protectedExchanges == nil {
			protectedExchanges = protectedToolExchangeIndices(prepared)
		}
	}
	projected := prepared
	if modelMessagesBytes(prepared) > opts.MaxBytes {
		ensureProtected()
		projected = compactToBudgetCached(cloneProjectionMessages(prepared), opts, protectedExchanges, rootTaskIndex, cache)
	}
	if ok, messageTokens := projectionFitsRequestBudget(projected, requestBudget, requestOverhead); ok {
		return projected, messageTokens
	}
	ensureProtected()

	var estimates projectionEstimateCache
	fits := func(candidate []model.Message) (bool, int) {
		tokens := estimates.tokens(candidate)
		return tokens+requestOverhead <= requestBudget, tokens
	}
	const minimumBytes = 4 * 1024
	low := minimumBytes
	high := opts.MaxBytes - 1
	var best []model.Message
	bestMessageTokens := 0

	for attempt := 0; attempt < 8 && low <= high; attempt++ {
		mid := low + (high-low+1)/2
		candidateOpts := opts
		candidateOpts.MaxBytes = mid
		candidate := compactToBudgetCached(cloneProjectionMessages(prepared), candidateOpts, protectedExchanges, rootTaskIndex, cache)
		if ok, messageTokens := fits(candidate); ok {
			best = candidate
			bestMessageTokens = messageTokens

			low = mid + 1
			continue
		}
		high = mid - 1
	}
	if best != nil {
		return best, bestMessageTokens
	}

	// A pinned continuation prefix or a protocol-critical tool tail can be
	// larger than the normal floor. Retain the existing emergency squeeze for
	// that exceptional case, rather than relaxing those correctness invariants.
	opts.MaxBytes = minimumBytes
	lastMessageTokens := 0

	for attempt := 0; attempt < 5; attempt++ {
		if attempt == 0 {
			projected = compactToBudgetCached(cloneProjectionMessages(prepared), opts, protectedExchanges, rootTaskIndex, cache)
		} else {
			projected = CompactModelMessages(messages, opts)
		}
		var ok bool
		ok, lastMessageTokens = fits(projected)
		if ok {
			break
		}
		if opts.RecentMessages <= 8 && opts.KeepReasoningRecent <= 2 && opts.OldToolBytes <= 192 && opts.OldToolArgumentBytes <= 192 && opts.OldAssistantBytes <= 240 {
			break
		}
		opts.RecentMessages = maxProjectionInt(8, opts.RecentMessages*3/4)
		opts.KeepReasoningRecent = maxProjectionInt(2, opts.KeepReasoningRecent*3/4)
		opts.OldToolBytes = maxProjectionInt(192, opts.OldToolBytes*3/4)
		opts.OldToolArgumentBytes = maxProjectionInt(192, opts.OldToolArgumentBytes*3/4)
		opts.OldAssistantBytes = maxProjectionInt(240, opts.OldAssistantBytes*3/4)
	}
	return projected, lastMessageTokens
}

// projectionTokenBudget derives the request overhead (everything but message
// content) from originalEstimate instead of re-running EstimateRequestTokens
// on a Messages=nil probe. The two are equivalent: EstimateRequestTokens
// computes Tools and Fixed independently of Messages, and a nil Messages
// slice always estimates to 1 token (the "messages":null JSON envelope), so
// the probe's Total is always 1 + originalEstimate.Tools + originalEstimate.Fixed.
func projectionTokenBudget(req model.ChatRequest, originalEstimate model.RequestTokenEstimate, contextWindow int, scale float64) (messageBudget, requestBudget int) {
	overhead := 1 + originalEstimate.Tools + originalEstimate.Fixed
	completionReserve := requestedCompletionReserve(req, contextWindow)
	safetyReserve := contextWindow / 20
	if safetyReserve < 1024 {
		safetyReserve = 1024
	}
	if safetyReserve > 32*1024 {
		safetyReserve = 32 * 1024
	}
	requestBudget = contextWindow - completionReserve - safetyReserve
	if requestBudget < 2048 {
		requestBudget = maxProjectionInt(1024, contextWindow*3/5)
	}
	messageBudget = requestBudget - overhead
	if messageBudget < 1024 {
		messageBudget = 1024
	}
	messageBudget = int(math.Floor(float64(messageBudget) * scale))
	if messageBudget < 1024 {
		messageBudget = 1024
	}
	requestBudget = overhead + messageBudget
	return messageBudget, requestBudget
}

func requestedCompletionReserve(req model.ChatRequest, contextWindow int) int {
	reserve := req.MaxCompletionTokens
	if req.MaxTokens > reserve {
		reserve = req.MaxTokens
	}
	minimum := 2048
	if contextWindow >= 128*1024 {
		minimum = 8 * 1024
	}
	if contextWindow >= 512*1024 {
		minimum = 16 * 1024
	}
	if reserve < minimum {
		reserve = minimum
	}
	maximum := contextWindow / 3
	if maximum > 0 && reserve > maximum {
		reserve = maximum
	}
	return reserve
}

func adaptiveContextOptions(contextWindow, messageBudget int, scale float64) EfficientContextOptions {
	opts := DefaultEfficientContextOptions()
	opts.MaxBytes = maxProjectionInt(4*1024, messageBudget*4)
	opts.RecentMessages = clampProjectionInt(contextWindow/4096, 24, 192)
	opts.KeepReasoningRecent = clampProjectionInt(opts.RecentMessages/4, 8, 32)
	// Use a context-scaled protected envelope instead of OpenCode's fixed
	// 20K/40K token thresholds. At 128K this preserves roughly 2K tokens per
	// older tool result; at larger windows it grows with the model while the
	// request budget remains the final authority. This keeps DeepSeek's broad
	// context useful without allowing one noisy result to dominate a request.
	opts.OldToolBytes = clampProjectionInt(contextWindow/16, opts.OldToolBytes, 64*1024)
	opts.OldToolArgumentBytes = clampProjectionInt(contextWindow/128, opts.OldToolArgumentBytes, 16*1024)
	opts.OldAssistantBytes = clampProjectionInt(contextWindow/32, opts.OldAssistantBytes, 24*1024)

	if scale < 0.75 {
		opts.RecentMessages = maxProjectionInt(12, int(float64(opts.RecentMessages)*scale))
		opts.KeepReasoningRecent = maxProjectionInt(4, int(float64(opts.KeepReasoningRecent)*scale))
		opts.OldToolBytes = maxProjectionInt(384, int(float64(opts.OldToolBytes)*scale))
		opts.OldToolArgumentBytes = maxProjectionInt(256, int(float64(opts.OldToolArgumentBytes)*scale))
		opts.OldAssistantBytes = maxProjectionInt(512, int(float64(opts.OldAssistantBytes)*scale))
	}
	return opts
}

func finishProjectionStats(original, projected []model.Message, stats ContextProjectionStats) ([]model.Message, ContextProjectionStats) {
	stats.ProjectedBytes = modelMessagesBytes(projected)
	stats.MessagesAfter = len(projected)
	stats.ToolResultsCompacted, stats.ToolBytesCompacted, stats.ReasoningBytesRemoved = projectionReductions(original, projected)
	stats.HistoryCollapsed = len(projected) != len(original)
	stats.Compacted = stats.MessagesAfter != stats.MessagesBefore ||
		stats.ProjectedBytes < stats.OriginalBytes ||
		stats.ProjectedTokens < stats.OriginalTokens
	return projected, stats
}

// projectionReductions reports only reductions that can be paired by message
// index. A collapsed historical prefix is reported separately because its
// replacement summary is intentionally not a one-to-one message mapping.
func projectionReductions(original, projected []model.Message) (toolResults, toolBytes, reasoningBytes int) {
	limit := len(original)
	if len(projected) < limit {
		limit = len(projected)
	}
	for i := 0; i < limit; i++ {
		before, after := original[i], projected[i]
		if before.Role == "tool" && after.Role == "tool" {
			beforeBytes := len(GetContentAsString(before.Content))
			afterBytes := len(GetContentAsString(after.Content))
			if afterBytes < beforeBytes {
				toolResults++
				toolBytes += beforeBytes - afterBytes
			}
		}
		if before.Role == "assistant" && after.Role == "assistant" {
			beforeBytes := len(before.Reasoning)
			afterBytes := len(after.Reasoning)
			if afterBytes < beforeBytes {
				reasoningBytes += beforeBytes - afterBytes
			}
		}
	}
	return toolResults, toolBytes, reasoningBytes
}

func cloneProjectionMessages(messages []model.Message) []model.Message {
	return cloneAndIndexProjectionMessages(messages, nil)
}

// Index original arguments before the clone's tool calls are compacted.
func cloneAndIndexProjectionMessages(messages []model.Message, signatures map[string]*model.FunctionCall) []model.Message {
	cloned := make([]model.Message, len(messages))
	copy(cloned, messages)
	toolTotal, reasoningTotal := 0, 0
	for i := range messages {
		if signatures != nil && messages[i].Role == "assistant" {
			for j := range messages[i].ToolCalls {
				call := &messages[i].ToolCalls[j]
				if call.ID != "" {
					signatures[call.ID] = &call.Function
				}
			}
		}
		toolTotal += len(messages[i].ToolCalls)
		reasoningTotal += len(messages[i].ReasoningDetails)
	}
	var toolBuf []model.ToolCall
	if toolTotal > 0 {
		toolBuf = make([]model.ToolCall, toolTotal)
	}
	var reasoningBuf []model.ReasoningDetail
	if reasoningTotal > 0 {
		reasoningBuf = make([]model.ReasoningDetail, reasoningTotal)
	}
	toolOffset, reasoningOffset := 0, 0
	for i := range cloned {
		if n := len(messages[i].ToolCalls); n > 0 {
			cloned[i].ToolCalls = toolBuf[toolOffset : toolOffset+n : toolOffset+n]
			copy(cloned[i].ToolCalls, messages[i].ToolCalls)
			toolOffset += n
		} else {
			cloned[i].ToolCalls = nil
		}
		if n := len(messages[i].ReasoningDetails); n > 0 {
			cloned[i].ReasoningDetails = reasoningBuf[reasoningOffset : reasoningOffset+n : reasoningOffset+n]
			copy(cloned[i].ReasoningDetails, messages[i].ReasoningDetails)
			reasoningOffset += n
		} else {
			cloned[i].ReasoningDetails = nil
		}
	}
	return cloned
}

func normalizedProjectionScale(scale float64) float64 {
	if scale <= 0 || scale > 1 {
		return 1
	}
	if scale < 0.2 {
		return 0.2
	}
	return scale
}

func clampProjectionInt(value, minimum, maximum int) int {
	if value < minimum {
		return minimum
	}
	if value > maximum {
		return maximum
	}
	return value
}

func maxProjectionInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func projectionFitsRequestBudget(messages []model.Message, requestBudget, requestOverhead int) (bool, int) {
	tokens := model.EstimateMessagesBytes(messages) / 4
	return tokens+requestOverhead <= requestBudget, tokens
}

// Each probe owns its clone, so the previous probe stays immutable. Keep at
// most one set of costs and compare values even when prefix collapse moves
// a different message into the same slot.
type projectionEstimateCache struct {
	previous []model.Message
	sizes    []int
}

func (c *projectionEstimateCache) tokens(messages []model.Message) int {
	if len(messages) == 0 {
		return model.EstimateMessagesBytes(messages) / 4
	}
	if len(c.sizes) < len(messages) {
		c.sizes = make([]int, len(messages))
		c.previous = nil
	}
	total := 1 + len(messages) // brackets and inter-message commas
	for i := range messages {
		if i >= len(c.previous) || !sameProjectionMessage(&c.previous[i], &messages[i]) {
			c.sizes[i] = model.EstimateMessageBytes(messages[i])
		}
		total += c.sizes[i]
	}
	c.previous = messages
	return total / 4
}

func sameProjectionMessage(a, b *model.Message) bool {
	// Structured content and provider reasoning can contain mutable or
	// uncomparable values. Always remeasure those messages.
	switch a.Content.(type) {
	case nil, string:
		return a.Content == b.Content && a.Role == b.Role && a.ToolCallID == b.ToolCallID &&
			a.Name == b.Name && a.Reasoning == b.Reasoning &&
			len(a.ReasoningDetails) == 0 && len(b.ReasoningDetails) == 0 &&
			slices.Equal(a.ToolCalls, b.ToolCalls)
	default:
		return false
	}
}
