package conversation

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestCompactModelMessages_PreservesRecentAndCompactsOldExecution(t *testing.T) {
	large := strings.Repeat("execution output ", 500)
	messages := []model.Message{
		{Role: "user", Content: "keep my steering exactly"},
		{Role: "assistant", Reasoning: strings.Repeat("private reasoning ", 100), ToolCalls: []model.ToolCall{{ID: "one", Function: model.FunctionCall{Name: "run_shell", Arguments: `{}`}}}},
		{Role: "tool", Name: "run_shell", ToolCallID: "one", Content: large},
		{Role: "assistant", Content: strings.Repeat("old explanation ", 500), Reasoning: "old thought"},
		{Role: "user", Content: "latest"},
		{Role: "assistant", Reasoning: "recent thought", ToolCalls: []model.ToolCall{{ID: "two", Function: model.FunctionCall{Name: "read_file", Arguments: `{}`}}}},
		{Role: "tool", Name: "read_file", ToolCallID: "two", Content: large},
	}

	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages:      3,
		OldToolBytes:        240,
		OldAssistantBytes:   240,
		KeepReasoningRecent: 3,
		MaxBytes:            1 << 20,
	})
	if got[0].Content != messages[0].Content {
		t.Fatal("user steering was changed")
	}
	if got[1].Reasoning != "" || len(got[1].ToolCalls) != 1 {
		t.Fatal("old reasoning should be removed without removing its tool call")
	}
	if len(got[2].Content.(string)) > 240 || !strings.Contains(got[2].Content.(string), "compacted") {
		t.Fatalf("old tool output was not compacted: %q", got[2].Content)
	}
	if got[5].Reasoning != "recent thought" || got[6].Content != large {
		t.Fatal("recent execution context was modified")
	}
	if messages[1].Reasoning == "" || messages[2].Content != large {
		t.Fatal("input transcript was mutated")
	}
}

func TestCompactModelMessages_CompactsOldToolArgumentsWithoutMutatingTranscript(t *testing.T) {
	arguments := `{"path":"pkg/example.go","content":"` + strings.Repeat("generated source ", 1000) + `"}`
	messages := []model.Message{
		{Role: "assistant", ToolCalls: []model.ToolCall{{
			ID: "write", Function: model.FunctionCall{Name: "write_file", Arguments: arguments},
		}}},
		{Role: "tool", Name: "write_file", ToolCallID: "write", Content: "ok"},
		{Role: "user", Content: "continue"},
	}

	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages: 1, OldToolBytes: 100, OldToolArgumentBytes: 300,
		OldAssistantBytes: 100, KeepReasoningRecent: 1, MaxBytes: 1 << 20,
	})
	compacted := got[0].ToolCalls[0].Function.Arguments
	if len(compacted) > 300 {
		t.Fatalf("compacted arguments = %d bytes, want <= 300", len(compacted))
	}
	var summary map[string]any
	if err := json.Unmarshal([]byte(compacted), &summary); err != nil {
		t.Fatalf("compacted arguments are not valid JSON: %v", err)
	}
	if summary["_buckley_compacted"] != true || summary["path"] != "pkg/example.go" {
		t.Fatalf("compacted arguments lost useful identity: %#v", summary)
	}
	if messages[0].ToolCalls[0].Function.Arguments != arguments {
		t.Fatal("input transcript was mutated")
	}
}

func TestCompactModelMessages_PreservesRecentToolArguments(t *testing.T) {
	arguments := `{"content":"` + strings.Repeat("x", 2000) + `"}`
	messages := []model.Message{{
		Role: "assistant", ToolCalls: []model.ToolCall{{
			ID: "write", Function: model.FunctionCall{Name: "write_file", Arguments: arguments},
		}},
	}}
	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages: 2, OldToolArgumentBytes: 100, KeepReasoningRecent: 1, MaxBytes: 1 << 20,
	})
	if got[0].ToolCalls[0].Function.Arguments != arguments {
		t.Fatal("recent tool arguments were compacted")
	}
}

func TestCompactModelMessagesForRequest_AccountsForSmallContextWindow(t *testing.T) {
	messages := make([]model.Message, 30)
	for i := range messages {
		messages[i] = model.Message{Role: "tool", Name: "run_shell", Content: strings.Repeat("x", 4000)}
	}
	req := model.ChatRequest{
		Model:     "small",
		MaxTokens: 2048,
		Tools: []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":        "large_schema",
				"description": strings.Repeat("schema ", 500),
			},
		}},
	}
	got := CompactModelMessagesForRequest(messages, req, 8192)
	if size := modelMessagesBytes(got); size > 16_384 {
		t.Fatalf("projected messages = %d bytes, want <= 16384", size)
	}
	if got[len(got)-1].Content != messages[len(messages)-1].Content {
		t.Fatal("immediate result tail should remain exact")
	}
}

func TestCompactModelMessagesForRequest_CollapsesPrefixAndKeepsToolPair(t *testing.T) {
	messages := []model.Message{{Role: "system", Content: "protected instructions"}}
	for i := 0; i < 100; i++ {
		messages = append(messages, model.Message{Role: "user", Content: strings.Repeat("old request ", 100)})
	}
	messages = append(messages,
		model.Message{Role: "assistant", ToolCalls: []model.ToolCall{{
			ID: "tail-call", Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"large.go"}`},
		}}},
		model.Message{Role: "tool", Name: "read_file", ToolCallID: "tail-call", Content: strings.Repeat("result ", 1000)},
		model.Message{Role: "user", Content: "finish this"},
	)

	got := CompactModelMessagesForRequest(messages, model.ChatRequest{MaxTokens: 2048}, 8192)
	if len(got) >= len(messages) {
		t.Fatalf("historical prefix was not collapsed: %d messages", len(got))
	}
	if got[0].Content != "protected instructions" {
		t.Fatal("system instructions were not preserved")
	}
	var assistantFound bool
	for _, msg := range got {
		if assistantHasToolCall(msg, "tail-call") {
			assistantFound = true
		}
	}
	if !assistantFound {
		t.Fatal("assistant side of retained tool result pair was dropped")
	}
	if got[len(got)-1].Content != "finish this" {
		t.Fatal("latest user steering was not preserved")
	}
}

func TestSafeToolPairTailStart_LinkedResults(t *testing.T) {
	messages := []model.Message{
		{Role: "user", Content: "inspect files"},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "first"}}},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "second"}}},
		{Role: "tool", ToolCallID: "first"},
		{Role: "tool", ToolCallID: "second"},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "duplicate"}}},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "duplicate"}}},
		{Role: "tool", ToolCallID: "duplicate"},
		{Role: "tool", ToolCallID: "orphan"},
	}
	for _, tc := range []struct {
		name        string
		start, want int
	}{
		{"negative", -1, 0},
		{"transitive rewind", 4, 1},
		{"earliest duplicate", 7, 5},
		{"orphan", 8, 8},
	} {
		if got := safeToolPairTailStart(messages, tc.start); got != tc.want {
			t.Errorf("%s: start %d yielded %d, want %d", tc.name, tc.start, got, tc.want)
		}
	}
}

func TestCompactModelMessagesForRequest_CollapseRetainsRootTaskBoundaries(t *testing.T) {
	const acceptance = "ACCEPTANCE: close the service before the store and run the race test"
	task := "Edit only the four gRPC subscription fixtures. " + strings.Repeat("Preserve existing behavior and avoid production changes. ", 20) + acceptance
	messages := []model.Message{
		{Role: "system", Content: "follow repository instructions"},
		{Role: "user", Content: task},
	}
	for i := 0; i < 24; i++ {
		callID := fmt.Sprintf("read-%d", i)
		messages = append(messages,
			model.Message{Role: "assistant", ToolCalls: []model.ToolCall{{
				ID: callID, Function: model.FunctionCall{Name: "read_file", Arguments: fmt.Sprintf(`{"path":"file-%d.go"}`, i)},
			}}},
			model.Message{Role: "tool", Name: "read_file", ToolCallID: callID, Content: strings.Repeat("repository evidence ", 500)},
		)
	}
	messages = append(messages, model.Message{Role: "user", Content: "finish the requested change"})

	got := CompactModelMessagesForRequest(messages, model.ChatRequest{MaxTokens: 2048}, 8192)
	var projected strings.Builder
	for _, msg := range got {
		projected.WriteString(GetContentAsString(msg.Content))
		projected.WriteByte('\n')
	}
	text := projected.String()
	if !strings.Contains(text, "root task") {
		t.Fatalf("collapsed history omitted root-task label:\n%s", text)
	}
	if !strings.Contains(text, "Edit only the four gRPC subscription fixtures") {
		t.Fatalf("collapsed history omitted task beginning:\n%s", text)
	}
	if !strings.Contains(text, acceptance) {
		t.Fatalf("collapsed history omitted task acceptance criteria:\n%s", text)
	}
}

func TestCompactModelMessages_DeduplicatesOldToolResults(t *testing.T) {
	messages := []model.Message{
		{Role: "tool", Name: "read_file", ToolCallID: "one", Content: "same"},
		{Role: "tool", Name: "read_file", ToolCallID: "two", Content: "same"},
	}
	got := CompactModelMessages(messages, EfficientContextOptions{RecentMessages: 1, OldToolBytes: 100, KeepReasoningRecent: 1, MaxBytes: 1 << 20})
	if !strings.Contains(got[0].Content.(string), "duplicate") {
		t.Fatalf("duplicate result not replaced: %q", got[0].Content)
	}
}

func TestCompactModelMessages_DeduplicatesRepeatedToolArgumentsNotDifferentReads(t *testing.T) {
	messages := []model.Message{
		{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID: "call-old", Type: "function",
				Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"same.go"}`},
			}},
		},
		{Role: "tool", ToolCallID: "call-old", Name: "read_file", Content: "old result"},
		{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID: "call-different", Type: "function",
				Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"different.go"}`},
			}},
		},
		{Role: "tool", ToolCallID: "call-different", Name: "read_file", Content: "old result"},
		{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID: "call-new", Type: "function",
				Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"same.go"}`},
			}},
		},
		{Role: "tool", ToolCallID: "call-new", Name: "read_file", Content: "new result"},
	}

	projected := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages: 1, OldToolBytes: 256, OldToolArgumentBytes: 256,
		OldAssistantBytes: 256, KeepReasoningRecent: 1, MaxBytes: 1 << 20,
	})
	if got := projected[1].Content.(string); !strings.Contains(got, "duplicate read_file result omitted") {
		t.Fatalf("repeated operation was not deduplicated: %q", got)
	}
	if got := projected[3].Content.(string); got != "old result" && strings.Contains(got, "duplicate") {
		t.Fatalf("different read was incorrectly deduplicated: %q", got)
	}
}

func TestCompactModelMessages_UnansweredToolCallReasoningSurvivesAggressiveCompaction(t *testing.T) {
	messages := []model.Message{
		{Role: "user", Content: "investigate the failure"},
		{Role: "assistant", Content: strings.Repeat("padding ", 400)},
		{Role: "user", Content: "keep going"},
		{Role: "assistant", Content: strings.Repeat("padding ", 400)},
		{Role: "user", Content: "and more"},
		// The final assistant turn calls a tool but has no matching tool
		// result yet: its reasoning must survive even with KeepReasoningRecent
		// forced to zero and RecentMessages forced to one.
		{
			Role:      "assistant",
			Reasoning: "still deciding which file needs the fix",
			ToolCalls: []model.ToolCall{{
				ID:       "pending-1",
				Type:     "function",
				Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"main.go"}`},
			}},
		},
	}

	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages:       1,
		OldToolBytes:         64,
		OldToolArgumentBytes: 64,
		OldAssistantBytes:    64,
		KeepReasoningRecent:  0,
		MaxBytes:             1 << 20,
	})

	last := got[len(got)-1]
	if last.Reasoning != "still deciding which file needs the fix" {
		t.Fatalf("unanswered tool call reasoning was stripped: %q", last.Reasoning)
	}
	if len(last.ToolCalls) != 1 || last.ToolCalls[0].ID != "pending-1" {
		t.Fatalf("unanswered tool call was altered: %#v", last.ToolCalls)
	}
}

func TestCompactModelMessages_UnansweredToolCallReasoningSurvivesBudgetSqueeze(t *testing.T) {
	large := strings.Repeat("x", 5000)
	messages := make([]model.Message, 0, 12)
	for i := 0; i < 8; i++ {
		messages = append(messages,
			model.Message{Role: "user", Content: large},
			model.Message{Role: "assistant", Content: large, Reasoning: "old thought"},
		)
	}
	messages = append(messages, model.Message{
		Role:      "assistant",
		Reasoning: "must not be stripped: awaiting tool result",
		ToolCalls: []model.ToolCall{{
			ID:       "pending-2",
			Type:     "function",
			Function: model.FunctionCall{Name: "run_shell", Arguments: `{"command":"go test ./..."}`},
		}},
	})

	// A tiny MaxBytes forces the budget squeeze pass (and, if still over
	// budget, the historical-prefix collapse) to run over every message.
	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages:       2,
		OldToolBytes:         64,
		OldToolArgumentBytes: 64,
		OldAssistantBytes:    64,
		KeepReasoningRecent:  1,
		MaxBytes:             512,
	})

	var found bool
	for _, msg := range got {
		for _, call := range msg.ToolCalls {
			if call.ID == "pending-2" {
				found = true
				if msg.Reasoning != "must not be stripped: awaiting tool result" {
					t.Fatalf("unanswered tool call reasoning was stripped under budget pressure: %q", msg.Reasoning)
				}
			}
		}
	}
	if !found {
		t.Fatal("pending tool call message was dropped entirely by budget squeeze")
	}
}

func TestCompactModelMessages_PinnedFromIndexPassesRepresentedPrefixThroughUntouched(t *testing.T) {
	large := strings.Repeat("y", 6000)
	messages := []model.Message{
		// Represented prefix: everything before the boundary is inside the
		// provider's continuation window and must stay byte-identical.
		{Role: "system", Content: "instructions"},
		{Role: "user", Content: large},
		{Role: "assistant", Content: large, Reasoning: "pinned reasoning must survive"},
		// Unrepresented suffix: new messages since the last commit; these
		// remain eligible for shaping.
		{Role: "user", Content: "continue the investigation"},
		{Role: "assistant", Reasoning: "stale reasoning", Content: large},
		{Role: "tool", Name: "read_file", ToolCallID: "n/a", Content: large},
	}
	pinnedFromIndex := 3

	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages:       1,
		OldToolBytes:         32,
		OldToolArgumentBytes: 32,
		OldAssistantBytes:    32,
		KeepReasoningRecent:  0,
		MaxBytes:             1 << 20, // large enough to avoid the historical-prefix collapse path
		PinnedFromIndex:      pinnedFromIndex,
	})

	for i := 0; i < pinnedFromIndex; i++ {
		if !reflect.DeepEqual(got[i], messages[i]) {
			t.Fatalf("represented message %d was modified: got %#v, want %#v", i, got[i], messages[i])
		}
	}
	// The unrepresented suffix remains eligible for compaction where the
	// recency windows allow it (the reasoning-strip rule still applies to
	// suffix messages outside KeepReasoningRecent).
	if got[4].Reasoning == messages[4].Reasoning {
		t.Fatal("expected unrepresented suffix reasoning outside the recency window to be stripped")
	}
}

func TestCompactModelMessages_EnforcesBurstBudget(t *testing.T) {
	messages := make([]model.Message, 20)
	for i := range messages {
		messages[i] = model.Message{Role: "tool", Name: "run_shell", Content: strings.Repeat("x", 10_000)}
	}
	got := CompactModelMessages(messages, EfficientContextOptions{
		RecentMessages: 20, OldToolBytes: 200, OldToolArgumentBytes: 200, OldAssistantBytes: 200,
		KeepReasoningRecent: 2, MaxBytes: 70_000,
	})
	if size := modelMessagesBytes(got); size > 70_000 {
		t.Fatalf("compacted size = %d, want <= 70000", size)
	}
	if got[len(got)-1].Content != messages[len(messages)-1].Content {
		t.Fatal("immediate tail should remain exact")
	}
}
