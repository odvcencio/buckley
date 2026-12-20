package conversation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/model"
)

// EfficientContextOptions controls the request-time projection of durable
// history. It never mutates Conversation.Messages.
type EfficientContextOptions struct {
	RecentMessages       int
	OldToolBytes         int
	OldToolArgumentBytes int
	OldAssistantBytes    int
	KeepReasoningRecent  int
	MaxBytes             int

	// PinnedFromIndex marks the end of the represented prefix: every message
	// at an index below it must pass through byte-identical — no reasoning
	// stripping, no content truncation, no collapsing. That prefix is the
	// region an active provider continuation window already owns (decision
	// 0001): the provider shapes that context, and the continuation cursor
	// fingerprints it, so any mutation forces a full-retransmit reset.
	// Shaping applies only to the suffix at or after this index. Zero or
	// negative disables the pin (no active continuation window).
	PinnedFromIndex int
}

// DefaultEfficientContextOptions keeps enough exact history for the current
// work while making old execution evidence cheap to carry forward.
func DefaultEfficientContextOptions() EfficientContextOptions {
	return EfficientContextOptions{
		RecentMessages:       32,
		OldToolBytes:         1200,
		OldToolArgumentBytes: 512,
		OldAssistantBytes:    1600,
		KeepReasoningRecent:  8,
		MaxBytes:             180 * 1024,
	}
}

// ToEfficientModelMessages returns a compact model-facing view while the full
// persisted transcript remains available for UI history and session resume.
func (c *Conversation) ToEfficientModelMessages() []model.Message {
	if c == nil {
		return nil
	}
	return CompactModelMessages(c.ToModelMessages(), DefaultEfficientContextOptions())
}

// CompactModelMessagesForRequest derives a conservative message budget from a
// model context window after accounting for tool schemas, request controls, and
// a completion reserve. A zero contextWindow uses the stable default budget.
func CompactModelMessagesForRequest(messages []model.Message, req model.ChatRequest, contextWindow int) []model.Message {
	projected, _ := ProjectModelMessagesForRequest(messages, req, contextWindow, 1)
	return projected
}

// CompactModelMessagesForRequestPinned behaves like CompactModelMessagesForRequest,
// except every message before pinnedFromIndex is treated as already
// represented inside an active provider continuation window (decision 0001)
// and passed through untouched; only the suffix from pinnedFromIndex on may
// be shaped.
func CompactModelMessagesForRequestPinned(messages []model.Message, req model.ChatRequest, contextWindow, pinnedFromIndex int) []model.Message {
	projected, _ := ProjectModelMessagesForRequestPinned(messages, req, contextWindow, 1, pinnedFromIndex)
	return projected
}

// CompactModelMessages prunes stale high-volume fields without removing tool
// call/result pairs required by chat-completion APIs. Unanswered calls and
// the current signed tool turn stay exact regardless of recency windows.
func CompactModelMessages(messages []model.Message, opts EfficientContextOptions) []model.Message {
	if opts.RecentMessages <= 0 {
		pinned := opts.PinnedFromIndex
		opts = DefaultEfficientContextOptions()
		opts.PinnedFromIndex = pinned
	}
	result, protectedExchanges, rootTaskIndex := prepareModelMessages(messages, opts)
	return compactToBudget(result, opts, protectedExchanges, rootTaskIndex)
}

// ProjectToolResultMessages bounds the model-facing text of completed tool
// results. The source history, tool identities and assistant signatures stay
// available for subsequent requests and for evidence retention.
func ProjectToolResultMessages(messages []model.Message, maxBytes int) ([]model.Message, bool) {
	var projected []model.Message
	for i, msg := range messages {
		text, ok := msg.Content.(string)
		if msg.Role != "tool" || !ok || len(text) <= maxBytes {
			continue
		}
		if projected == nil {
			projected = append([]model.Message(nil), messages...)
		}
		projected[i].Content = compactHistoricalContent(text, maxBytes, "tool result")
	}
	if projected == nil {
		return messages, false
	}
	return projected, true
}

func prepareModelMessages(messages []model.Message, opts EfficientContextOptions) ([]model.Message, map[int]bool, int) {
	recentStart := len(messages) - opts.RecentMessages
	if recentStart < 0 {
		recentStart = 0
	}
	hasReasoning, hasOldToolResult, hasOldToolCall := false, false, false
	for i := range messages {
		msg := &messages[i]
		if msg.Role == "assistant" && (msg.Reasoning != "" || len(msg.ReasoningDetails) > 0) {
			hasReasoning = true
		}
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 && i < recentStart {
			hasOldToolCall = true
		}
		if msg.Role == "tool" && i < recentStart && (opts.PinnedFromIndex <= 0 || i >= opts.PinnedFromIndex) {
			if content, ok := msg.Content.(string); ok && content != "" {
				hasOldToolResult = true
			}
		}
	}
	var toolCallSignatures map[string]*model.FunctionCall
	if hasOldToolResult {
		toolCallSignatures = make(map[string]*model.FunctionCall)
	}
	result := cloneAndIndexProjectionMessages(messages, toolCallSignatures)
	reasoningStart := len(result) - opts.KeepReasoningRecent
	if reasoningStart < 0 {
		reasoningStart = 0
	}

	var protectedExchanges map[int]bool
	if hasReasoning || hasOldToolCall {
		protectedExchanges = protectedToolExchangeIndices(result)
	}
	rootTaskIndex := firstUserMessageIndex(result)

	// DCP-style deduplication is keyed by the operation (tool + arguments),
	// not by output text. Two different reads can legitimately return the same
	// bytes; only a repeated operation is safe to replace with its newest
	// result. Tool messages without a matching assistant call fall back to
	// output identity for backwards-compatible transcripts.
	type toolResultIdentity struct{ name, body string }
	identityFor := func(name, body string) toolResultIdentity {
		// Preserve the old name+NUL+body boundary even for imported NUL names.
		if at := strings.IndexByte(name, 0); at >= 0 {
			return toolResultIdentity{name[:at], name[at+1:] + "\x00" + body}
		}
		return toolResultIdentity{name, body}
	}
	var seenToolResults map[toolResultIdentity]int
	if hasOldToolResult {
		seenToolResults = make(map[toolResultIdentity]int)
	}
	for i := len(result) - 1; i >= 0; i-- {
		msg := &result[i]
		pinned := opts.PinnedFromIndex > 0 && i < opts.PinnedFromIndex
		if i < reasoningStart && msg.Role == "assistant" && !pinned && !protectedExchanges[i] {
			msg.Reasoning = ""
			msg.ReasoningDetails = nil
		}
		var identity toolResultIdentity
		var hasIdentity bool
		if hasOldToolResult && msg.Role == "tool" {
			if content, ok := msg.Content.(string); ok && content != "" {
				if call, matched := toolCallSignatures[msg.ToolCallID]; matched {
					identity = identityFor(call.Name, call.Arguments)
				} else {
					identity = identityFor(msg.Name, content)
				}
				hasIdentity = true
			}
		}
		if i >= recentStart || pinned || protectedExchanges[i] {
			if hasIdentity {
				seenToolResults[identity] = i
			}
			continue
		}
		switch msg.Role {
		case "tool":
			content, ok := msg.Content.(string)
			if !ok || content == "" {
				continue
			}
			if newer, duplicate := seenToolResults[identity]; duplicate {
				msg.Content = fmt.Sprintf("[duplicate %s result omitted; same as later message %d]", toolLabel(msg.Name), newer+1)
				continue
			}
			seenToolResults[identity] = i
			msg.Content = compactHistoricalContent(content, opts.OldToolBytes, "tool output")
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				compactToolCallArguments(msg.ToolCalls, opts.OldToolArgumentBytes)
				continue
			}
			if content, ok := msg.Content.(string); ok {
				msg.Content = compactHistoricalContent(content, opts.OldAssistantBytes, "assistant response")
			}
		}
	}
	return result, protectedExchanges, rootTaskIndex
}

func firstUserMessageIndex(messages []model.Message) int {
	// The earliest user turn carries the portable root request. Later steering
	// remains in the recent tail, while this bounded anchor preserves scope.
	for i, msg := range messages {
		if msg.Role == "user" && strings.TrimSpace(GetContentAsString(msg.Content)) != "" {
			return i
		}
	}
	return -1
}

// protectedToolExchangeIndices protects the signed turn and any unanswered
// calls, including available results from the same batch.
func protectedToolExchangeIndices(messages []model.Message) map[int]bool {
	hasCalls := false
	for _, msg := range messages {
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			hasCalls = true
			break
		}
	}
	if !hasCalls {
		return make(map[int]bool)
	}
	answered := make(map[string]bool)
	for _, msg := range messages {
		if msg.Role == "tool" && msg.ToolCallID != "" {
			answered[msg.ToolCallID] = true
		}
	}
	protected := make(map[int]bool)
	signedStart := signedToolTurnStart(len(messages), func(i int) (string, any, []model.ToolCall, []model.ReasoningDetail) {
		msg := messages[i]
		return msg.Role, msg.Content, msg.ToolCalls, msg.ReasoningDetails
	})
	for i := signedStart; i < len(messages); i++ {
		protected[i] = true
	}
	var exchangeIDs map[string]bool
	for i, msg := range messages {
		if msg.Role != "assistant" || len(msg.ToolCalls) == 0 {
			continue
		}
		for _, call := range msg.ToolCalls {
			if !answered[call.ID] {
				protected[i] = true
				break
			}
		}
		if protected[i] {
			if exchangeIDs == nil {
				exchangeIDs = make(map[string]bool)
			}
			for _, call := range msg.ToolCalls {
				if call.ID != "" {
					exchangeIDs[call.ID] = true
				}
			}
		}
	}
	if len(exchangeIDs) > 0 {
		for i, msg := range messages {
			if msg.Role == "tool" && exchangeIDs[msg.ToolCallID] {
				protected[i] = true
			}
		}
	}
	return protected
}

type toolArgumentCacheKey struct {
	arguments string
	limit     int
}

type toolArgumentCache map[toolArgumentCacheKey]string

func compactToBudget(messages []model.Message, opts EfficientContextOptions, protectedExchanges map[int]bool, rootTaskIndex int) []model.Message {
	return compactToBudgetCached(messages, opts, protectedExchanges, rootTaskIndex, nil)
}

func compactToBudgetCached(messages []model.Message, opts EfficientContextOptions, protectedExchanges map[int]bool, rootTaskIndex int, cache toolArgumentCache) []model.Message {
	totalBytes := modelMessagesBytes(messages)
	if opts.MaxBytes <= 0 || totalBytes <= opts.MaxBytes {
		return messages
	}
	if protectedExchanges == nil {
		protectedExchanges = protectedToolExchangeIndices(messages)
	}
	// Keep the immediate action/result tail exact. If a burst of verbose tools
	// filled the nominal recent window, compact the oldest part of that burst.
	keepTail := 2
	stop := len(messages) - keepTail
	if stop < 0 {
		stop = 0
	}
	start := 0
	if opts.PinnedFromIndex > 0 {
		// The represented prefix is immutable; the squeeze may only shape the
		// unrepresented suffix. If that cannot reach the budget, the caller's
		// epoch rule resets the continuation and recompiles in full.
		start = opts.PinnedFromIndex
	}
	for i := start; i < stop && totalBytes > opts.MaxBytes; i++ {
		if protectedExchanges[i] {
			continue
		}
		msg := &messages[i]
		before := modelMessageBytes(*msg)
		switch msg.Role {
		case "tool":
			if content, ok := msg.Content.(string); ok {
				msg.Content = compactHistoricalContent(content, opts.OldToolBytes, "tool output")
			}
		case "assistant":
			msg.Reasoning = ""
			msg.ReasoningDetails = nil
			if len(msg.ToolCalls) > 0 {
				compactToolCallArgumentsCached(msg.ToolCalls, opts.OldToolArgumentBytes, cache)
			} else {
				if content, ok := msg.Content.(string); ok {
					msg.Content = compactHistoricalContent(content, opts.OldAssistantBytes, "assistant response")
				}
			}
		case "user":
			if content, ok := msg.Content.(string); ok {
				if i == rootTaskIndex {
					msg.Content = compactRootTaskContent(content, rootTaskBudget(opts.MaxBytes))
				} else {
					msg.Content = compactHistoricalContent(content, 800, "user message")
				}
			}
		}
		totalBytes += modelMessageBytes(*msg) - before
	}
	for i := start; i < stop && totalBytes > opts.MaxBytes; i++ {
		if protectedExchanges[i] {
			continue
		}
		msg := &messages[i]
		before := modelMessageBytes(*msg)
		switch msg.Role {
		case "tool":
			if content, ok := msg.Content.(string); ok {
				msg.Content = compactHistoricalContent(content, 192, "tool output")
			}
		case "assistant":
			msg.Reasoning = ""
			msg.ReasoningDetails = nil
			if len(msg.ToolCalls) > 0 {
				compactToolCallArgumentsCached(msg.ToolCalls, 192, cache)
			} else if content, ok := msg.Content.(string); ok {
				msg.Content = compactHistoricalContent(content, 240, "assistant response")
			}
		case "user":
			if content, ok := msg.Content.(string); ok {
				if i == rootTaskIndex {
					msg.Content = compactRootTaskContent(content, rootTaskBudget(opts.MaxBytes))
				} else {
					msg.Content = compactHistoricalContent(content, 240, "user message")
				}
			}
		}
		totalBytes += modelMessageBytes(*msg) - before
	}
	if totalBytes > opts.MaxBytes {
		return collapseHistoricalPrefix(messages, opts.MaxBytes, opts.PinnedFromIndex, protectedExchanges)
	}
	return messages
}

func collapseHistoricalPrefix(messages []model.Message, maxBytes, pinnedFromIndex int, protectedExchanges map[int]bool) []model.Message {
	if len(messages) <= 2 {
		return messages
	}
	if pinnedFromIndex > 0 {
		// The historical prefix is exactly the region an active continuation
		// window represents; collapsing it would break the cursor fingerprint.
		// Return unchanged and let the caller's epoch rule reset the
		// continuation deliberately before recompiling in full.
		return messages
	}
	tailBoundary := len(messages) - 2
	tailStart := safeToolPairTailStart(messages, tailBoundary)
	if tailStart <= 0 {
		return messages
	}

	protected := make([]model.Message, 0, tailStart)
	var exchanges []model.Message
	collapsed := make([]model.Message, 0, tailStart)
	for i, msg := range messages[:tailStart] {
		if protectedExchanges[i] {
			exchanges = append(exchanges, msg)
		} else if msg.Role == "system" {
			protected = append(protected, msg)
		} else {
			collapsed = append(collapsed, msg)
		}
	}
	if len(collapsed) == 0 {
		return messages
	}

	summaryLimit := maxBytes / 4
	if summaryLimit < 512 {
		summaryLimit = 512
	}
	if summaryLimit > 4096 {
		summaryLimit = 4096
	}
	summary := deterministicHistorySummary(collapsed, summaryLimit)
	result := make([]model.Message, 0, len(protected)+len(exchanges)+1+len(messages)-tailStart)
	result = append(result, protected...)
	result = append(result, model.Message{Role: "system", Content: summary})
	result = append(result, exchanges...)
	result = append(result, messages[tailStart:]...)
	return result
}

func safeToolPairTailStart(messages []model.Message, start int) int {
	if start <= 0 {
		return 0
	}
	if start >= len(messages) {
		return start
	}

	// Only index results in the retained tail. Each rewind can expose
	// more results, including earlier uses of an already matched ID.
	needed := make(map[string]bool)
	include := func(from, to int) {
		for i := from; i < to; i++ {
			if messages[i].Role == "tool" && messages[i].ToolCallID != "" {
				needed[messages[i].ToolCallID] = true
			}
		}
	}
	include(start, len(messages))
	if len(needed) == 0 {
		return start
	}
	for i := start - 1; i >= 0; i-- {
		if messages[i].Role != "assistant" {
			continue
		}
		for _, call := range messages[i].ToolCalls {
			if needed[call.ID] {
				include(i+1, start)
				start = i
				break
			}
		}
	}
	return start
}

func assistantHasToolCall(msg model.Message, id string) bool {
	if msg.Role != "assistant" {
		return false
	}
	for _, call := range msg.ToolCalls {
		if call.ID == id {
			return true
		}
	}
	return false
}

func deterministicHistorySummary(messages []model.Message, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%d earlier messages compacted for this model context; full history remains available in the session]", len(messages))
	rootTaskIndex := firstUserMessageIndex(messages)
	if rootTaskIndex >= 0 {
		const label = "\n- root task: "
		remaining := limit - b.Len() - len(label)
		if remaining > 0 {
			taskBudget := limit * 2 / 3
			if taskBudget > 2048 {
				taskBudget = 2048
			}
			if taskBudget > remaining {
				taskBudget = remaining
			}
			b.WriteString(label)
			b.WriteString(compactRootTaskContent(GetContentAsString(messages[rootTaskIndex].Content), taskBudget))
		}
	}
	indices := make([]int, 0, 12)
	for i, msg := range messages {
		if i != rootTaskIndex && msg.Role == "user" && len(indices) < 1 {
			indices = append(indices, i)
		}
	}
	start := len(messages) - 10
	if start < 0 {
		start = 0
	}
	for i := start; i < len(messages); i++ {
		if i == rootTaskIndex {
			continue
		}
		duplicate := false
		for _, existing := range indices {
			if existing == i {
				duplicate = true
				break
			}
		}
		if !duplicate {
			indices = append(indices, i)
		}
	}
	for _, index := range indices {
		msg := messages[index]
		label := msg.Role
		text := strings.Join(strings.Fields(GetContentAsString(msg.Content)), " ")
		if len(msg.ToolCalls) > 0 {
			names := make([]string, 0, len(msg.ToolCalls))
			for _, call := range msg.ToolCalls {
				names = append(names, call.Function.Name)
			}
			text = "called " + strings.Join(names, ", ")
		} else if msg.Role == "tool" && msg.Name != "" {
			label = "tool " + msg.Name
		}
		if text == "" {
			continue
		}
		b.WriteString("\n- ")
		b.WriteString(label)
		b.WriteString(": ")
		b.WriteString(utf8Prefix(text, 180))
		if b.Len() >= limit {
			break
		}
	}
	return utf8Prefix(b.String(), limit)
}

func rootTaskBudget(maxBytes int) int {
	budget := maxBytes / 6
	if budget < 256 {
		return 256
	}
	if budget > 2048 {
		return 2048
	}
	return budget
}

func compactRootTaskContent(content string, limit int) string {
	if limit <= 0 || len(content) <= limit {
		return content
	}
	marker := fmt.Sprintf("\n… [root task middle compacted; %d bytes omitted] …\n", len(content)-limit)
	available := limit - len(marker)
	if available < 80 {
		return utf8Prefix(content, limit)
	}
	head := available * 2 / 3
	tail := available - head
	return utf8Prefix(content, head) + marker + utf8Suffix(content, tail)
}

func compactToolCallArguments(calls []model.ToolCall, limit int) {
	compactToolCallArgumentsCached(calls, limit, nil)
}

func compactToolCallArgumentsCached(calls []model.ToolCall, limit int, cache toolArgumentCache) {
	if limit <= 0 {
		return
	}
	for i := range calls {
		calls[i].Function.Arguments = compactToolArgumentsCached(calls[i].Function.Arguments, limit, cache)
	}
}

func compactToolArgumentsCached(arguments string, limit int, cache toolArgumentCache) string {
	if cache != nil && len(arguments) > 4096 {
		key := toolArgumentCacheKey{arguments: arguments, limit: limit}
		if cached, ok := cache[key]; ok {
			return cached
		}
		result := compactToolArguments(arguments, limit)
		cache[key] = result
		return result
	}
	return compactToolArguments(arguments, limit)
}

func compactToolArguments(arguments string, limit int) string {
	if len(arguments) <= limit {
		return arguments
	}
	hasher := sha256.New()
	var block [32 << 10]byte
	for remaining := arguments; len(remaining) > 0; {
		n := copy(block[:], remaining)
		hasher.Write(block[:n])
		remaining = remaining[n:]
	}
	var digest [sha256.Size]byte
	sum := hasher.Sum(digest[:0])
	summary := map[string]any{
		"_buckley_compacted": true,
		"original_bytes":     len(arguments),
		"sha256":             hex.EncodeToString(sum[:6]),
	}
	var parsed map[string]argumentHint
	if json.Unmarshal([]byte(arguments), &parsed) == nil {
		for _, key := range []string{"path", "file", "command", "query", "pattern", "url", "name"} {
			value, ok := parsed[key]
			if !ok {
				continue
			}
			switch typed := value.value.(type) {
			case string:
				summary[key] = utf8Prefix(typed, 200)
			case float64, bool:
				summary[key] = typed
			}
		}
	}
	encoded, _ := json.Marshal(summary)
	if len(encoded) <= limit {
		return string(encoded)
	}
	delete(summary, "command")
	delete(summary, "query")
	delete(summary, "pattern")
	encoded, _ = json.Marshal(summary)
	if len(encoded) <= limit {
		return string(encoded)
	}
	for _, key := range []string{"path", "file", "url", "name"} {
		if value, ok := summary[key].(string); ok {
			summary[key] = utf8Prefix(value, 48)
		}
	}
	encoded, _ = json.Marshal(summary)
	if len(encoded) <= limit {
		return string(encoded)
	}
	for _, key := range []string{"path", "file", "url", "name"} {
		delete(summary, key)
	}
	encoded, _ = json.Marshal(summary)
	return string(encoded)
}

func modelMessagesBytes(messages []model.Message) int {
	total := 0
	for _, msg := range messages {
		total += modelMessageBytes(msg)
	}
	return total
}

func modelMessageBytes(msg model.Message) int {
	total := len(GetContentAsString(msg.Content)) + len(msg.Reasoning)
	for _, call := range msg.ToolCalls {
		total += len(call.Function.Name) + len(call.Function.Arguments)
	}
	for _, detail := range msg.ReasoningDetails {
		total += len(detail.Text) + len(detail.Summary) + len(detail.Data)
	}
	return total
}

func toolLabel(name string) string {
	if strings.TrimSpace(name) == "" {
		return "tool"
	}
	return name
}

func compactHistoricalContent(content string, limit int, label string) string {
	if limit <= 0 || len(content) <= limit {
		return content
	}
	marker := fmt.Sprintf("\n… [%s compacted; %d bytes omitted] …\n", label, len(content)-limit)
	available := limit - len(marker)
	if available < 80 {
		return marker
	}
	head := available * 2 / 3
	tail := available - head
	return utf8Prefix(content, head) + marker + utf8Suffix(content, tail)
}

func utf8Prefix(value string, bytes int) string {
	if bytes >= len(value) {
		return value
	}
	for bytes > 0 && !utf8.RuneStart(value[bytes]) {
		bytes--
	}
	return value[:bytes]
}

func utf8Suffix(value string, bytes int) string {
	if bytes >= len(value) {
		return value
	}
	start := len(value) - bytes
	for start < len(value) && !utf8.RuneStart(value[start]) {
		start++
	}
	return value[start:]
}
