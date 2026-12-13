package model

import (
	"fmt"
	"strings"
	"testing"
)

func TestNormalizeChatMessages_MistralMixedSanitizedAndPrespecifiedIDsAcrossProviderSwitch(t *testing.T) {
	t.Parallel()
	originals := []string{"functions.shell.0", "000000000", "functions.shell.99", "000000001", "tool-1_!", "000000002"}
	messages := make([]Message, 0, 2*len(originals))
	for _, id := range originals {
		call := ToolCall{ID: id}
		call.Function.Name = "shell"
		call.Function.Arguments = "{}"
		messages = append(messages,
			Message{Role: "assistant", ToolCalls: []ToolCall{call}},
			Message{Role: "tool", ToolCallID: id, Content: "ok", Name: "shell"},
		)
	}
	assertPairedUnique := func(msgs []Message, label string) map[string]bool {
		if len(msgs) != 2*len(originals) {
			t.Fatalf("%s: messages = %d, want %d", label, len(msgs), 2*len(originals))
		}
		seen := map[string]bool{}
		for i := range originals {
			callID := msgs[2*i].ToolCalls[0].ID
			if msgs[2*i+1].ToolCallID != callID {
				t.Fatalf("%s pair %d (%q): tool ID %q != call ID %q", label, i, originals[i], msgs[2*i+1].ToolCallID, callID)
			}
			if seen[callID] {
				t.Fatalf("%s pair %d: duplicate ID %q", label, i, callID)
			}
			seen[callID] = true
		}
		return seen
	}
	mistral := normalizeChatMessagesWithOptions(messages, "mistral", "mistral-large", providerTransformOptions{})
	seen := assertPairedUnique(mistral, "mistral")
	for id := range seen {
		if len(id) != 9 || strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
			t.Fatalf("mistral ID %q is not 9-char alphanumeric", id)
		}
	}
	if got := mistral[2].ToolCalls[0].ID; got != "000000000" {
		t.Fatalf("prespecified 000000000 = %q", got)
	}
	if mistral[4].ToolCalls[0].ID == "functions" || mistral[6].ToolCalls[0].ID == "000000001" {
		t.Fatalf("collisions not reallocated: %q, %q", mistral[4].ToolCalls[0].ID, mistral[6].ToolCalls[0].ID)
	}
	// Provider switch: re-normalizing Mistral output for another provider
	// must preserve uniqueness and call/result pairing.
	switchSame := normalizeChatMessagesWithOptions(mistral, "openai", "gpt-5", providerTransformOptions{})
	assertPairedUnique(switchSame, "openai-after-mistral")
	// And the original history normalized directly for the other provider.
	assertPairedUnique(normalizeChatMessagesWithOptions(messages, "openai", "gpt-5", providerTransformOptions{}), "openai")
}

func TestNormalizeChatMessages_MistralCollisionBeyond999_ShellIDsStayUniqueAndPaired(t *testing.T) {
	t.Parallel()

	const total = 2000
	build := func() []Message {
		messages := make([]Message, 0, 2*total)
		for i := 0; i < total; i++ {
			originalID := fmt.Sprintf("functions.shell.%d", i)
			var calls []ToolCall
			call := ToolCall{ID: originalID}
			call.Function.Name = "shell"
			call.Function.Arguments = "{}"
			calls = append(calls, call)
			messages = append(messages,
				Message{Role: "assistant", ToolCalls: calls},
				Message{Role: "tool", ToolCallID: originalID, Content: "ok", Name: "shell"},
			)
		}
		return messages
	}

	normalized := normalizeChatMessagesWithOptions(build(), "mistral", "mistral-large", providerTransformOptions{})
	if len(normalized) != 2*total {
		t.Fatalf("normalized messages = %d, want %d", len(normalized), 2*total)
	}

	seen := make(map[string]bool, total)
	for i := 0; i < total; i++ {
		assistant := normalized[2*i]
		tool := normalized[2*i+1]
		if len(assistant.ToolCalls) != 1 {
			t.Fatalf("pair %d: assistant tool calls = %d, want 1", i, len(assistant.ToolCalls))
		}
		callID := assistant.ToolCalls[0].ID
		if tool.ToolCallID != callID {
			t.Fatalf("pair %d: tool ToolCallID = %q, want matching call ID %q", i, tool.ToolCallID, callID)
		}
		if len(callID) != 9 {
			t.Fatalf("pair %d: call ID %q length = %d, want exactly 9", i, callID, len(callID))
		}
		for _, r := range callID {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
				t.Fatalf("pair %d: call ID %q contains non-ASCII-alphanumeric %q", i, callID, r)
			}
		}
		if seen[callID] {
			t.Fatalf("pair %d: duplicate call ID %q", i, callID)
		}
		seen[callID] = true
	}
	if len(seen) != total {
		t.Fatalf("unique call IDs = %d, want %d", len(seen), total)
	}

	// The first occurrence keeps its sanitized nine-character ID unchanged:
	// "functions.shell.0" strips dots to "functionsshell0", truncated to 9.
	if first := normalized[0].ToolCalls[0].ID; first != "functions" {
		t.Fatalf("first call ID = %q, want %q", first, "functions")
	}

	// Deterministic: normalizing the same history again yields identical IDs.
	again := normalizeChatMessagesWithOptions(build(), "mistral", "mistral-large", providerTransformOptions{})
	if len(again) != len(normalized) {
		t.Fatalf("second normalized length = %d, want %d", len(again), len(normalized))
	}
	for i := range normalized {
		if len(normalized[i].ToolCalls) == 0 {
			continue
		}
		if again[i].ToolCalls[0].ID != normalized[i].ToolCalls[0].ID {
			t.Fatalf("message %d: second call ID = %q, want deterministic %q", i, again[i].ToolCalls[0].ID, normalized[i].ToolCalls[0].ID)
		}
	}
}
