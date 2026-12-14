package agentloop

import (
	"encoding/json"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

// marshalBaselineConservativeBound is the explicit pre-optimization baseline:
// it retains the json.Marshal(req) buffer and derives the bound from
// len(encoded), exactly as conservativeRequestInputTokenBound did before it
// switched to a counting writer. Parity with this baseline proves the
// counting encoder (including its trailing-newline adjustment and HTML
// escaping) produces the identical bound.
func marshalBaselineConservativeBound(req model.ChatRequest) (int, error) {
	encoded, err := json.Marshal(req)
	if err != nil {
		return 0, err
	}
	items := len(req.Messages) + len(req.Tools) + 1
	bound := len(encoded) + conservativeProviderFramingTokens + items*conservativeProviderFramingTokensPerItem
	bound = max(bound, model.EstimateRequestTokens(req).Total)
	return bound, nil
}

func costBoundTestRequests() map[string]model.ChatRequest {
	multiMessage := []model.Message{
		{Role: "system", Content: "You are helpful. Escape <tag>&> and compare a < b && c > d."},
		{Role: "user", Content: "Please review <tag>&> — héllo wörld, こんにちは 🌍"},
		{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID:       "call_<tag>&>_1",
				Type:     "function",
				Function: model.FunctionCall{Name: "edit_file", Arguments: `{"path":"<tag>&>.go"}`},
			}},
		},
		{Role: "tool", Name: "edit_file", ToolCallID: "call_<tag>&>_1", Content: "edited <tag>&> héllo 🌍"},
		{Role: "assistant", Content: "Done — see <tag>&> and \"quoted\" text.\nSecond line."},
		{Role: "user", Content: []model.ContentPart{{Type: "text", Text: "follow up <tag>&> ünïcodé"}}},
	}
	for i := 0; i < 16; i++ {
		multiMessage = append(multiMessage, model.Message{
			Role:    "user",
			Content: strings.Repeat("history <tag>&> héllo 🌍 ", i+1),
		})
	}

	return map[string]model.ChatRequest{
		"empty_request": {},
		"model_only":    {Model: "test-model"},
		"html_and_unicode": {
			Model: "test-model",
			Messages: []model.Message{
				{Role: "system", Content: "<tag>&>"},
				{Role: "user", Content: "a < b && c > d — héllo wörld, ünïcodé, こんにちは 🌍 \"quoted\" \n\t"},
				{Role: "user", Content: "line\u2028separator\u2029paragraph"},
				{Role: "user", Content: string([]byte{0xff, '<', '&', '>'})},
			},
		},
		"tool_definitions": {
			Model:      "test-model",
			ToolChoice: "auto",
			Messages: []model.Message{
				{Role: "user", Content: "Use the tools <tag>&>"},
			},
			Tools: []map[string]any{
				{
					"type": "function",
					"function": map[string]any{
						"name":        "edit_<tag>&>",
						"description": "Edit a file <tag>&> héllo 🌍",
						"parameters": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":    map[string]any{"type": "string", "description": "path <tag>&>"},
								"content": map[string]any{"type": "string"},
							},
							"required": []string{"path", "content"},
						},
					},
				},
				{
					"type": "function",
					"function": map[string]any{
						"name":       "run_<tag>&>",
						"parameters": map[string]any{"type": "object"},
					},
				},
			},
		},
		"multi_message_history": {
			Model:      "test-model",
			ToolChoice: "auto",
			Messages:   multiMessage,
			Tools: []map[string]any{{
				"type":     "function",
				"function": map[string]any{"name": "edit_file", "description": "Edit <tag>&>"},
			}},
		},
	}
}

func TestConservativeRequestInputTokenBoundMatchesMarshalBaseline(t *testing.T) {
	t.Parallel()

	for name, req := range costBoundTestRequests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := conservativeRequestInputTokenBound(req)
			if err != nil {
				t.Fatalf("conservativeRequestInputTokenBound: %v", err)
			}
			want, err := marshalBaselineConservativeBound(req)
			if err != nil {
				t.Fatalf("marshal baseline: %v", err)
			}
			if got != want {
				encoded, marshalErr := json.Marshal(req)
				if marshalErr != nil {
					t.Fatalf("bound = %d, want %d (marshal baseline re-check: %v)", got, want, marshalErr)
				}
				t.Fatalf("bound = %d, want %d (len(json.Marshal(req)) = %d)", got, want, len(encoded))
			}
		})
	}
}

func TestConservativeRequestInputTokenBoundRejectsUnmarshalableRequest(t *testing.T) {
	t.Parallel()

	req := model.ChatRequest{
		Model: "test-model",
		Tools: []map[string]any{{"bad": make(chan int)}},
	}

	if _, err := conservativeRequestInputTokenBound(req); err == nil {
		t.Fatal("conservativeRequestInputTokenBound succeeded, want error for unmarshalable tool definition")
	}
	if _, err := marshalBaselineConservativeBound(req); err == nil {
		t.Fatal("marshal baseline succeeded, want error for unmarshalable tool definition")
	}
}

var conservativeBoundBenchmarkSink int

func BenchmarkConservativeRequestInputTokenBound(b *testing.B) {
	req := costBoundTestRequests()["multi_message_history"]

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bound, err := conservativeRequestInputTokenBound(req)
		if err != nil {
			b.Fatalf("conservativeRequestInputTokenBound: %v", err)
		}
		conservativeBoundBenchmarkSink = bound
	}
}
