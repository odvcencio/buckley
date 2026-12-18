package conversation

import (
	"fmt"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestProjectModelMessagesForRequest_PreservesHistoryInLongWindow(t *testing.T) {
	messages := make([]model.Message, 80)
	for i := range messages {
		messages[i] = model.Message{
			Role:    "assistant",
			Content: strings.Repeat("long-context evidence ", 220),
		}
	}

	projected, stats := ProjectModelMessagesForRequest(messages, model.ChatRequest{Model: "long"}, 1_000_000, 1)
	if stats.Compacted {
		t.Fatalf("unexpected compaction: %+v", stats)
	}
	if len(projected) != len(messages) {
		t.Fatalf("projected messages = %d, want %d", len(projected), len(messages))
	}
	if projected[0].Content != messages[0].Content || projected[len(projected)-1].Content != messages[len(messages)-1].Content {
		t.Fatal("long-window projection changed exact history")
	}
	projected[0].Content = "mutated"
	if messages[0].Content == "mutated" {
		t.Fatal("projection aliases durable message structs")
	}
}

func TestProjectModelMessagesForRequest_CompactsNearWindowLimit(t *testing.T) {
	messages := make([]model.Message, 60)
	for i := range messages {
		messages[i] = model.Message{
			Role:    "tool",
			Name:    "read_file",
			Content: strings.Repeat("large tool evidence ", 500),
		}
	}

	projected, stats := ProjectModelMessagesForRequest(messages, model.ChatRequest{MaxTokens: 2048}, 16_384, 1)
	if !stats.Compacted {
		t.Fatalf("expected compaction: %+v", stats)
	}
	if stats.ProjectedTokens >= stats.OriginalTokens {
		t.Fatalf("projected tokens = %d, original = %d", stats.ProjectedTokens, stats.OriginalTokens)
	}
	if stats.ToolResultsCompacted == 0 || stats.ToolBytesCompacted == 0 {
		t.Fatalf("projection did not report selective tool pruning: %+v", stats)
	}
	if projected[len(projected)-1].Content != messages[len(messages)-1].Content {
		t.Fatal("immediate evidence tail should stay exact")
	}
}

func TestProjectModelMessagesForRequest_LongWindowUsesScaledToolEnvelope(t *testing.T) {
	messages := make([]model.Message, 25+32)
	for i := 0; i < 25; i++ {
		messages[i] = model.Message{Role: "tool", Name: "exec_program", Content: fmt.Sprintf("evidence-%d %s", i, strings.Repeat("evidence ", 2_500))}
	}
	for i := 45; i < len(messages); i++ {
		messages[i] = model.Message{Role: "assistant", Content: "recent review state"}
	}

	projected, stats := ProjectModelMessagesForRequest(messages, model.ChatRequest{MaxTokens: 2048}, 128*1024, 1)
	if !stats.Compacted || stats.ToolResultsCompacted == 0 {
		t.Fatalf("expected selectively compacted tool results: %+v", stats)
	}
	content, ok := projected[0].Content.(string)
	if !ok || len(content) <= 2_000 {
		t.Fatalf("long-window tool result was pruned too aggressively: %d bytes", len(content))
	}
}

func TestProjectModelMessagesForRequest_EmergencyScaleTightensProjection(t *testing.T) {
	messages := make([]model.Message, 70)
	for i := range messages {
		messages[i] = model.Message{
			Role:    "assistant",
			Content: strings.Repeat("working history ", 300),
		}
	}
	req := model.ChatRequest{Model: "provider"}

	_, normal := ProjectModelMessagesForRequest(messages, req, 256*1024, 1)
	_, emergency := ProjectModelMessagesForRequest(messages, req, 256*1024, 0.4)
	if !emergency.Emergency {
		t.Fatal("emergency projection was not marked")
	}
	if emergency.BudgetTokens >= normal.BudgetTokens {
		t.Fatalf("emergency budget = %d, normal = %d", emergency.BudgetTokens, normal.BudgetTokens)
	}
	if emergency.ProjectedTokens > normal.ProjectedTokens {
		t.Fatalf("emergency tokens = %d, normal = %d", emergency.ProjectedTokens, normal.ProjectedTokens)
	}
}

func TestProjectModelMessagesForRequest_PacksCloseToAvailableBudget(t *testing.T) {
	messages := make([]model.Message, 72)
	for i := range messages {
		messages[i] = model.Message{
			Role:    "assistant",
			Content: strings.Repeat("durable implementation evidence ", 180),
		}
	}
	req := model.ChatRequest{Model: "provider", MaxTokens: 2048}
	originalEstimate := model.EstimateRequestTokens(model.ChatRequest{Model: req.Model, MaxTokens: req.MaxTokens, Messages: messages})
	_, requestBudget := projectionTokenBudget(req, originalEstimate, 16_384, 1)

	_, stats := ProjectModelMessagesForRequest(messages, req, 16_384, 1)
	if stats.ProjectedTokens > requestBudget {
		t.Fatalf("projected tokens = %d, request budget = %d", stats.ProjectedTokens, requestBudget)
	}
	if stats.ProjectedTokens < requestBudget*9/10 {
		t.Fatalf("projected tokens = %d, want at least 90%% of request budget %d", stats.ProjectedTokens, requestBudget)
	}
}

func TestProjectModelMessagesForRequestPinned_RepresentedPrefixPassesThroughUntouched(t *testing.T) {
	messages := make([]model.Message, 60)
	for i := range messages {
		messages[i] = model.Message{
			Role:      "assistant",
			Content:   strings.Repeat("large tool evidence ", 500),
			Reasoning: "reasoning that must not be stripped once pinned",
		}
	}
	pinnedFromIndex := 40

	projected, stats := ProjectModelMessagesForRequestPinned(messages, model.ChatRequest{MaxTokens: 2048}, 16_384, 1, pinnedFromIndex)
	if !stats.ContinuationActive {
		t.Fatal("expected ContinuationActive to be reported")
	}
	// The represented prefix must survive byte-for-byte and by absolute
	// index: the continuation cursor fingerprints messages[0:pin], so no
	// message in that range may move, shrink, or lose reasoning.
	if len(projected) < pinnedFromIndex {
		t.Fatalf("projected messages = %d, want at least the represented prefix of %d", len(projected), pinnedFromIndex)
	}
	for i := 0; i < pinnedFromIndex; i++ {
		if projected[i].Content != messages[i].Content || projected[i].Reasoning != messages[i].Reasoning {
			t.Fatalf("represented message %d was modified: got %#v, want %#v", i, projected[i], messages[i])
		}
	}
}

func TestProjectModelMessagesForRequestPinned_RepeatedOverBudgetIsDeterministicAndDoesNotMutateSource(t *testing.T) {
	messages := make([]model.Message, 60)
	for i := range messages {
		messages[i] = model.Message{
			Role:    "tool",
			Name:    "read_file",
			Content: strings.Repeat("large pinned tool evidence ", 500),
		}
	}
	req := model.ChatRequest{MaxTokens: 2048}
	first, firstStats := ProjectModelMessagesForRequestPinned(messages, req, 16_384, 1, 40)
	second, secondStats := ProjectModelMessagesForRequestPinned(messages, req, 16_384, 1, 40)
	if firstStats != secondStats {
		t.Fatalf("repeated stats differ: %+v != %+v", firstStats, secondStats)
	}
	if len(first) != len(second) {
		t.Fatalf("repeated lengths differ: %d != %d", len(first), len(second))
	}
	for i := range first {
		if first[i].Role != second[i].Role || first[i].Name != second[i].Name || GetContentAsString(first[i].Content) != GetContentAsString(second[i].Content) || first[i].Reasoning != second[i].Reasoning {
			t.Fatalf("repeated projection differs at %d", i)
		}
		if GetContentAsString(messages[i].Content) != strings.Repeat("large pinned tool evidence ", 500) {
			t.Fatalf("source message %d was mutated", i)
		}
	}
	for i := 0; i < 40; i++ {
		if GetContentAsString(first[i].Content) != GetContentAsString(messages[i].Content) {
			t.Fatalf("pinned message %d was modified", i)
		}
	}
}

func TestProjectModelMessagesForRequest_UnknownWindowKeepsStableFallback(t *testing.T) {
	messages := make([]model.Message, 40)
	for i := range messages {
		messages[i] = model.Message{Role: "tool", Content: strings.Repeat("x", 10_000)}
	}

	_, stats := ProjectModelMessagesForRequest(messages, model.ChatRequest{}, 0, 1)
	if stats.ContextWindow != 0 || stats.BudgetTokens != DefaultEfficientContextOptions().MaxBytes/4 {
		t.Fatalf("unexpected fallback stats: %+v", stats)
	}
	if !stats.Compacted {
		t.Fatal("unknown-window fallback should retain bounded behavior")
	}
}

// TestProjectionTokenBudget_OverheadMatchesNilMessagesProbe proves the
// formula projectionTokenBudget uses -- 1 + originalEstimate.Tools +
// originalEstimate.Fixed -- is equivalent to the overhead a Messages=nil
// probe through EstimateRequestTokens would produce, across representative
// message counts. A nil Messages slice always estimates to 1 token (the
// "messages":null JSON envelope), and Tools/Fixed never depend on Messages,
// so the two must agree for any message count.
func TestProjectionTokenBudget_OverheadMatchesNilMessagesProbe(t *testing.T) {
	for _, count := range []int{0, 1, 7, 500} {
		t.Run(fmt.Sprintf("messages=%d", count), func(t *testing.T) {
			messages := make([]model.Message, count)
			for i := range messages {
				messages[i] = model.Message{Role: "user", Content: strings.Repeat("word ", 20)}
			}
			req := model.ChatRequest{Model: "openai/gpt-5.4", Messages: messages, MaxTokens: 4096}

			originalEstimate := model.EstimateRequestTokens(req)
			formulaOverhead := 1 + originalEstimate.Tools + originalEstimate.Fixed

			probe := req
			probe.Messages = nil
			probeOverhead := model.EstimateRequestTokens(probe).Total

			if formulaOverhead != probeOverhead {
				t.Fatalf("formula overhead = %d, nil-messages probe = %d", formulaOverhead, probeOverhead)
			}
		})
	}
}

func TestProjectionFitsRequestBudget_MatchesFullEstimate(t *testing.T) {
	req := model.ChatRequest{
		Model: "test/reasoning", MaxTokens: 512,
		Messages: []model.Message{{Role: "user", Content: strings.Repeat("Original context <>&\n", 128)}},
		Tools: []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name": "read_file", "description": strings.Repeat("Read an evidence file.\n", 128),
			},
		}},
		Reasoning: &model.ReasoningConfig{Effort: "low"},
	}
	estimate := model.EstimateRequestTokens(req)
	overhead := estimate.Tools + estimate.Fixed
	req.Messages = []model.Message{{Role: "user", Content: "Retained context <>&"}}
	fullEstimate := model.EstimateRequestTokens(req).Total
	if ok, tokens := projectionFitsRequestBudget(req.Messages, fullEstimate, overhead); !ok || tokens+overhead != fullEstimate {
		t.Fatal("projection should fit at the full request estimate")
	}
	if ok, _ := projectionFitsRequestBudget(req.Messages, fullEstimate-1, overhead); ok {
		t.Fatal("projection should not fit below the full request estimate")
	}
}

func TestProjectionEstimateCache_MatchesFullEstimate(t *testing.T) {
	var cache projectionEstimateCache
	messages := []model.Message{
		{Role: "user", Content: strings.Repeat("question <>&\n", 512)},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "call", Function: model.FunctionCall{Name: "read_file", Arguments: "long arguments"}}}},
		{Role: "tool", ToolCallID: "call", Content: strings.Repeat("中\t\xff", 8000)},
		{Role: "assistant", Reasoning: "original reasoning"},
	}
	check := func(candidate []model.Message) {
		t.Helper()
		if got, want := cache.tokens(candidate), model.EstimateRequestTokens(model.ChatRequest{Messages: candidate}).Messages; got != want {
			t.Fatalf("cached projection = %d tokens, want %d", got, want)
		}
	}
	check(nil)
	check([]model.Message{})
	check(messages)
	for _, mutate := range []func([]model.Message){
		func([]model.Message) {},
		func(m []model.Message) { m[1].ToolCalls[0].Function.Arguments = "x" },
		func(m []model.Message) { m[2].ToolCallID = "other-call"; m[2].Name = "read_file" },
		func(m []model.Message) { m[3].Reasoning = "" },
		func(m []model.Message) {
			m[3].ReasoningDetails = []model.ReasoningDetail{{Type: "reasoning.text", Text: "thought"}}
		},
		func(m []model.Message) { m[2].Content = []model.ContentPart{{Type: "text", Text: "tool"}} },
		func(m []model.Message) { m[2].Content = strings.Repeat("shorter", 100) },
	} {
		candidate := cloneProjectionMessages(messages)
		mutate(candidate)
		check(candidate)
		messages = candidate
	}
	check(messages[2:])
	check(messages)
}

func TestPrepareModelMessages_DuplicateCallIDUsesLastOriginalArguments(t *testing.T) {
	call := func(id, args string) model.Message {
		return model.Message{Role: "assistant", ToolCalls: []model.ToolCall{{ID: id, Function: model.FunctionCall{Name: "read_file", Arguments: args}}}}
	}
	args := strings.Repeat("original arguments ", 200)
	messages := []model.Message{
		call("a", "different arguments"),
		{Role: "tool", ToolCallID: "a", Content: "old result"},
		call("a", args),
		call("b", args),
		{Role: "tool", ToolCallID: "b", Content: "new result"},
		{Role: "user", Content: "next"},
	}
	opts := DefaultEfficientContextOptions()
	opts.RecentMessages = 3
	opts.OldToolArgumentBytes = 128
	projected, _, _ := prepareModelMessages(messages, opts)
	if !strings.Contains(projected[1].Content.(string), "[duplicate ") || projected[4].Content != "new result" {
		t.Fatalf("unexpected deduplication: old=%v new=%v", projected[1].Content, projected[4].Content)
	}
	if messages[2].ToolCalls[0].Function.Arguments != args {
		t.Fatal("projection mutated the original call")
	}
}
