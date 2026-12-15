package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/types"
)

const (
	defaultCompactionMaxRetries     = 3
	defaultCompactionRetryBaseDelay = time.Second
	maxToolCallSummaryArgRunes      = 200
)

type compactionDecision struct {
	strategy            string
	preserveRecent      int
	includePendingWork  bool
	includeToolTimeline bool
	includeFiles        bool
}

// CompactionManager handles conversation compaction
type CompactionManager struct {
	modelManager   *model.Manager
	cfg            *config.Config
	summaryTimeout time.Duration
	retryBaseDelay time.Duration
	engine         *rules.Engine
	evaluator      types.RuleEvaluator
}

// NewCompactionManager creates a new compaction manager
func NewCompactionManager(mgr *model.Manager, cfg *config.Config, engine ...*rules.Engine) *CompactionManager {
	timeout := 30 * time.Second
	if cfg != nil && cfg.Memory.SummaryTimeoutSecs > 0 {
		timeout = time.Duration(cfg.Memory.SummaryTimeoutSecs) * time.Second
	}
	cm := &CompactionManager{
		modelManager:   mgr,
		cfg:            cfg,
		summaryTimeout: timeout,
		retryBaseDelay: defaultCompactionRetryBaseDelay,
	}
	if len(engine) > 0 && engine[0] != nil {
		cm.engine = engine[0]
	}
	return cm
}

// SetEvaluator configures a strategy evaluator for enriched compaction decisions.
// When set, compaction evaluates the session/compaction strategy for mode and
// retention selection.
func (cm *CompactionManager) SetEvaluator(eval types.RuleEvaluator) {
	if cm == nil {
		return
	}
	cm.evaluator = eval
}

// ShouldCompact checks if a conversation should be compacted
func (cm *CompactionManager) ShouldCompact(conv *Conversation, maxTokens int) bool {
	if cm == nil || conv == nil || maxTokens <= 0 {
		return false
	}
	// Arbiter-based compaction evaluation
	if cm.engine != nil && maxTokens > 0 {
		ratio := float64(conv.TokenCount) / float64(maxTokens)
		matched, err := rules.Eval(cm.engine, "compaction", rules.ContextFacts{
			TokenCount:   conv.TokenCount,
			MaxTokens:    maxTokens,
			UsageRatio:   ratio,
			MessageCount: len(conv.Messages),
		})
		if err == nil && len(matched) > 0 {
			return matched[0].Action == "Compact"
		}
		// Eval error or no matches — fall through to legacy logic
	}

	// Legacy fallback
	thresholdRatio := 0.9
	if cm.cfg != nil && cm.cfg.Memory.AutoCompactThreshold > 0 && cm.cfg.Memory.AutoCompactThreshold <= 1 {
		thresholdRatio = cm.cfg.Memory.AutoCompactThreshold
	}
	threshold := float64(maxTokens) * thresholdRatio
	return float64(conv.TokenCount) >= threshold
}

// CompactionStrategy returns the compaction mode and how many recent messages
// to preserve, consulting the session/compaction arbiter strategy when an
// evaluator is configured. Falls back to defaults otherwise.
func (cm *CompactionManager) CompactionStrategy(conv *Conversation, maxTokens int) (strategy string, preserveRecent int) {
	if cm == nil || cm.evaluator == nil || maxTokens <= 0 {
		return "heuristic", 0
	}
	decision := cm.evaluateCompactionDecision(conv, maxTokens)
	return decision.strategy, decision.preserveRecent
}

func (cm *CompactionManager) evaluateCompactionDecision(conv *Conversation, maxTokens int) compactionDecision {
	decision := compactionDecision{
		strategy: "llm",
	}
	if cm == nil || cm.evaluator == nil || conv == nil {
		return decision
	}

	signals := ExtractSignals(conv.Messages)
	if maxTokens > 0 {
		signals.TokenUtilization = float64(conv.TokenCount) / float64(maxTokens)
	}

	facts := rules.CompactionFacts{
		TokenUtilization: signals.TokenUtilization,
		MessageCount:     signals.MessageCount,
		PendingWorkCount: len(signals.PendingWorkItems),
		UniqueFilesCount: len(uniqueStrings(signals.ReferencedFiles)),
		ToolsUsedCount:   len(signals.ToolTimeline),
	}
	result, err := cm.evaluator.EvalStrategy("session/compaction", "compaction_strategy", facts.ToMap())
	if err != nil {
		return decision
	}
	if s := strings.TrimSpace(result.String("strategy")); s != "" {
		decision.strategy = s
	}
	if n := result.Int("preserve_recent"); n > 0 {
		decision.preserveRecent = n
	}
	decision.includePendingWork = result.Bool("include_pending_work")
	decision.includeToolTimeline = result.Bool("include_tool_timeline")
	decision.includeFiles = result.Bool("include_files")
	return decision
}

// uniqueStrings returns a deduplicated copy of ss.
func uniqueStrings(ss []string) []string {
	seen := make(map[string]struct{}, len(ss))
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// Compact compacts a conversation by summarizing old messages using a
// background context.
func (cm *CompactionManager) Compact(conv *Conversation) error {
	return cm.CompactContext(context.Background(), conv)
}

// CompactContext compacts a conversation while respecting caller cancellation
// and consulting session/compaction when an evaluator is configured.
func (cm *CompactionManager) CompactContext(ctx context.Context, conv *Conversation) error {
	maxTokens := 0
	if cm != nil && cm.evaluator != nil && cm.modelManager != nil {
		if length, err := cm.modelManager.GetContextLength(cm.getUtilityModel()); err == nil && length > 0 {
			maxTokens = length
		}
	}
	return cm.CompactWithMaxTokens(ctx, conv, maxTokens)
}

// CompactWithMaxTokens compacts a conversation using maxTokens to compute
// token utilization for the session/compaction arbiter strategy.
func (cm *CompactionManager) CompactWithMaxTokens(ctx context.Context, conv *Conversation, maxTokens int) error {
	if conv == nil {
		return fmt.Errorf("conversation is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if len(conv.Messages) < 4 {
		return fmt.Errorf("not enough messages to compact (need at least 4)")
	}

	decision := cm.evaluateCompactionDecision(conv, maxTokens)

	toSummarize, toKeep, err := selectCompactionSegmentsWithPreserve(conv.Messages, decision.preserveRecent)
	if err != nil {
		return err
	}

	var summary string
	if strings.EqualFold(decision.strategy, "heuristic") {
		summary = buildHeuristicSummary(toSummarize, decision)
	} else {
		summary, err = cm.generateSummaryWithRetry(ctx, toSummarize, decision)
		if err != nil {
			// Do not destructively overwrite conv.Messages on summarization failure.
			return err
		}
	}

	if strings.TrimSpace(summary) == "" {
		return fmt.Errorf("compaction produced empty summary")
	}

	timestamp := time.Now()
	if len(toKeep) > 0 {
		timestamp = toKeep[0].Timestamp
	}

	// Replace old messages with summary message only after summarization succeeds.
	summaryMsg := Message{
		Role:      "system",
		Content:   fmt.Sprintf("[Summary of %d previous messages]\n\n%s", len(toSummarize), summary),
		Timestamp: timestamp,
		Tokens:    estimateTokens(summary),
		IsSummary: true,
	}

	conv.Messages = append([]Message{summaryMsg}, toKeep...)

	// Recalculate token count
	conv.UpdateTokenCount()
	conv.CompactionCount++

	return nil
}

func (cm *CompactionManager) generateSummaryWithRetry(ctx context.Context, toSummarize []Message, decision compactionDecision) (string, error) {
	var lastErr error
	baseDelay := cm.retryBaseDelay
	if baseDelay <= 0 {
		baseDelay = defaultCompactionRetryBaseDelay
	}

	for attempt := 0; attempt < defaultCompactionMaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return "", fmt.Errorf("compaction canceled: %w (last error: %v)", err, lastErr)
			}
			return "", fmt.Errorf("compaction canceled: %w", err)
		}

		summary, err := cm.generateSummary(ctx, toSummarize, decision)
		if err == nil {
			if strings.TrimSpace(summary) == "" {
				lastErr = fmt.Errorf("empty summary returned from model")
			} else {
				return summary, nil
			}
		} else {
			lastErr = err
		}

		// Do not retry if the caller's context was canceled or exceeded.
		if ctx.Err() != nil {
			return "", fmt.Errorf("compaction failed: %w", errors.Join(ctx.Err(), lastErr))
		}

		// Exponential backoff: 1x, 2x, 4x baseDelay, cancellable via ctx.Done().
		if attempt < defaultCompactionMaxRetries-1 {
			backoffDuration := time.Duration(1<<uint(attempt)) * baseDelay
			timer := time.NewTimer(backoffDuration)
			select {
			case <-ctx.Done():
				timer.Stop()
				return "", fmt.Errorf("compaction canceled during retry backoff: %w", errors.Join(ctx.Err(), lastErr))
			case <-timer.C:
			}
		}
	}

	return "", fmt.Errorf("compaction summarization failed after %d attempts: %w", defaultCompactionMaxRetries, lastErr)
}

func buildHeuristicSummary(messages []Message, decision compactionDecision) string {
	signals := ExtractSignals(messages)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Compacted %d earlier messages using heuristic summary.", len(messages)))

	if decision.includeFiles {
		files := uniqueStrings(signals.ReferencedFiles)
		if len(files) > 0 {
			b.WriteString("\n\nReferenced files:\n")
			for _, f := range files {
				b.WriteString("- " + f + "\n")
			}
		}
	}
	if decision.includeToolTimeline {
		tools := uniqueStrings(signals.ToolTimeline)
		if len(tools) > 0 {
			b.WriteString("\nTools used: " + strings.Join(tools, ", ") + "\n")
		}
	}
	if decision.includePendingWork && len(signals.PendingWorkItems) > 0 {
		b.WriteString("\nPending work:\n")
		for _, item := range signals.PendingWorkItems {
			b.WriteString("- " + truncateCompactionRunes(strings.TrimSpace(item), 160) + "\n")
		}
	}

	type excerptCandidate struct {
		role string
		text string
	}
	var candidates []excerptCandidate
	firstUser, lastUser := -1, -1
	for _, msg := range messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		text := strings.TrimSpace(GetContentAsString(msg.Content))
		if text == "" && len(msg.ToolCalls) > 0 {
			names := make([]string, 0, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				if tc.Function.Name != "" {
					names = append(names, tc.Function.Name)
				}
			}
			if len(names) > 0 {
				text = "called tools: " + strings.Join(names, ", ")
			}
		}
		if text == "" {
			continue
		}
		if msg.Role == "user" {
			if firstUser < 0 {
				firstUser = len(candidates)
			}
			lastUser = len(candidates)
		}
		candidates = append(candidates, excerptCandidate{role: msg.Role, text: text})
	}
	selected := make([]bool, len(candidates))
	selectedCount := 0
	pin := func(i int) {
		if i >= 0 && !selected[i] {
			selected[i] = true
			selectedCount++
		}
	}
	pin(firstUser)
	pin(lastUser)
	for i := len(candidates) - 1; i >= 0 && selectedCount < 6; i-- {
		pin(i)
	}
	var excerpts []string
	for i, c := range candidates {
		if !selected[i] {
			continue
		}
		excerpts = append(excerpts, fmt.Sprintf("- %s: %s", c.role, truncateCompactionRunes(collapseWhitespace(c.text), 160)))
	}
	if len(excerpts) > 0 {
		b.WriteString("\n\nKey turns:\n")
		b.WriteString(strings.Join(excerpts, "\n"))
	}
	return strings.TrimSpace(b.String())
}

// selectCompactionSegments splits messages into segments to summarize and to retain,
// always retaining system messages/persona/steering content and preserving
// tool-call/tool-result group boundaries.
func selectCompactionSegments(messages []Message) ([]Message, []Message, error) {
	return selectCompactionSegmentsWithPreserve(messages, 0)
}

func selectCompactionSegmentsWithPreserve(messages []Message, preserveRecent int) ([]Message, []Message, error) {
	if len(messages) < 4 {
		return nil, nil, fmt.Errorf("not enough messages to compact (need at least 4)")
	}

	var protected []Message
	var candidate []Message
	signedStart := signedToolTurnStart(len(messages), func(i int) (string, any, []model.ToolCall, []model.ReasoningDetail) {
		msg := messages[i]
		return msg.Role, msg.Content, msg.ToolCalls, msg.ReasoningDetails
	})
	keepFrom := len(messages)
	for i, msg := range messages {
		if i == signedStart {
			keepFrom = len(candidate)
		}
		if msg.Role == "system" && i < signedStart {
			protected = append(protected, msg)
			continue
		}
		candidate = append(candidate, msg)
	}

	if len(candidate) < 2 {
		return nil, nil, fmt.Errorf("not enough non-system messages to summarize")
	}

	var cutoff int
	if preserveRecent > 0 && len(candidate)-preserveRecent >= 1 {
		cutoff = len(candidate) - preserveRecent
	} else {
		cutoff = int(float64(len(candidate)) * 0.4)
		if cutoff < 2 {
			cutoff = 2 // Summarize at least 2 messages
		}
		if cutoff >= len(candidate) {
			cutoff = len(candidate) - 1
		}
	}
	cutoff = min(cutoff, keepFrom)
	if cutoff == 0 {
		return nil, nil, fmt.Errorf("cannot compact without splitting the current signed tool turn")
	}

	cutoff, err := adjustCutoffForToolBoundaries(candidate, cutoff)
	if err != nil {
		return nil, nil, err
	}

	toSummarize := append([]Message(nil), candidate[:cutoff]...)
	toKeep := make([]Message, 0, len(protected)+len(candidate)-cutoff)
	toKeep = append(toKeep, protected...)
	toKeep = append(toKeep, candidate[cutoff:]...)
	return toSummarize, toKeep, nil
}

// adjustCutoffForToolBoundaries ensures cutoff never separates an assistant
// tool-call message from its following tool result messages.
func adjustCutoffForToolBoundaries(candidate []Message, cutoff int) (int, error) {
	if cutoff <= 0 || cutoff >= len(candidate) {
		return 0, fmt.Errorf("invalid compaction cutoff %d for %d messages", cutoff, len(candidate))
	}
	if candidate[cutoff].Role != "tool" {
		return cutoff, nil
	}

	// Prefer extending the summarized segment through the end of the tool-result
	// group so long as at least one non-system message remains to keep.
	next := cutoff
	for next < len(candidate) && candidate[next].Role == "tool" {
		next++
	}
	if next < len(candidate) {
		return next, nil
	}

	// Extending would consume the entire conversation; instead pull cutoff back
	// before the entire tool-call + tool-result group so the group stays intact in toKeep.
	prev := cutoff
	for prev > 0 && candidate[prev-1].Role == "tool" {
		prev--
	}
	if prev > 0 && candidate[prev-1].Role == "assistant" && len(candidate[prev-1].ToolCalls) > 0 {
		prev--
	}
	if prev <= 0 {
		return 0, fmt.Errorf("cannot compact without splitting active tool-call group")
	}
	return prev, nil
}

// generateSummary generates a summary of messages using the LLM
func (cm *CompactionManager) generateSummary(ctx context.Context, messages []Message, decision compactionDecision) (string, error) {
	if cm == nil || cm.modelManager == nil {
		return "", fmt.Errorf("compaction requires a model manager")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// Format messages for summarization
	content := formatMessagesForSummary(messages)

	systemPrompt := "You are a conversation summarizer. Create a concise summary of this conversation segment, preserving key decisions, code snippets, technical details, and context. Be specific and factual."
	var focusHints []string
	if decision.includePendingWork {
		focusHints = append(focusHints, "explicitly list any pending or unfinished work items")
	}
	if decision.includeToolTimeline {
		focusHints = append(focusHints, "include the sequence of tool calls and their key outcomes")
	}
	if decision.includeFiles {
		focusHints = append(focusHints, "preserve exact file paths that were read or modified")
	}
	if len(focusHints) > 0 {
		systemPrompt += " Pay special attention to: " + strings.Join(focusHints, "; ") + "."
	}

	// Create summarization request using a cheap, fast model
	req := model.ChatRequest{
		Model: cm.getUtilityModel(),
		Messages: []model.Message{
			{
				Role:    "system",
				Content: systemPrompt,
			},
			{
				Role:    "user",
				Content: content,
			},
		},
		Temperature: 0.3, // Lower temperature for more consistent summaries
	}

	timeout := cm.summaryTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	// Derive timeout from caller context so cancellation propagates immediately.
	summaryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := cm.modelManager.ChatCompletion(summaryCtx, req)
	if err != nil {
		return "", err
	}

	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("no response from model")
	}

	return model.ExtractTextContent(resp.Choices[0].Message.Content)
}

// formatMessagesForSummary formats messages into a string for summarization,
// serializing tool calls (names and compact argument summaries) so tool-heavy
// turns retain actionable context.
func formatMessagesForSummary(messages []Message) string {
	var b strings.Builder

	b.WriteString("Summarize this conversation segment:\n\n")

	for i, msg := range messages {
		if msg.Role == "tool" && strings.TrimSpace(msg.Name) != "" {
			b.WriteString(fmt.Sprintf("[Message %d - %s (%s)]\n", i+1, msg.Role, strings.TrimSpace(msg.Name)))
		} else {
			b.WriteString(fmt.Sprintf("[Message %d - %s]\n", i+1, msg.Role))
		}
		text := GetContentAsString(msg.Content)
		if text != "" {
			b.WriteString(text)
			if len(msg.ToolCalls) > 0 {
				b.WriteString("\n")
			}
		}
		for _, tc := range msg.ToolCalls {
			name := strings.TrimSpace(tc.Function.Name)
			if name == "" {
				name = "unknown_tool"
			}
			args := summarizeToolArguments(tc.Function.Arguments, maxToolCallSummaryArgRunes)
			b.WriteString(fmt.Sprintf("Tool call: %s(%s)\n", name, args))
		}
		b.WriteString("\n\n")
	}

	b.WriteString("Provide a concise summary that preserves important information, decisions, and context.")

	return b.String()
}

func summarizeToolArguments(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var compacted bytes.Buffer
	if json.Compact(&compacted, []byte(trimmed)) == nil {
		trimmed = compacted.String()
	} else {
		trimmed = collapseWhitespace(trimmed)
	}
	return truncateCompactionRunes(trimmed, maxRunes)
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateCompactionRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "..."
		}
		count++
	}
	return s
}

// EstimateTokensSaved calculates how many tokens would be saved by compaction
func (cm *CompactionManager) EstimateTokensSaved(conv *Conversation) int {
	if len(conv.Messages) < 4 {
		return 0
	}

	cutoff := int(float64(len(conv.Messages)) * 0.4)
	if cutoff < 2 {
		cutoff = 2
	}

	// Calculate tokens in messages that would be summarized
	tokensBefore := 0
	for i := 0; i < cutoff; i++ {
		tokensBefore += conv.Messages[i].Tokens
	}

	// Estimate summary would be about 30% of original
	estimatedSummaryTokens := int(float64(tokensBefore) * 0.3)

	return tokensBefore - estimatedSummaryTokens
}

// getUtilityModel returns the configured compaction model. When no explicit
// override exists, compaction follows the commit model so routine context
// maintenance does not introduce a separate implicit provider route.
func (cm *CompactionManager) getUtilityModel() string {
	if cm.cfg != nil {
		if modelID := strings.TrimSpace(cm.cfg.Models.Utility.Compaction); modelID != "" {
			return modelID
		}
		return cm.cfg.GetUtilityCommitModel()
	}
	return config.DefaultCommitModel
}
