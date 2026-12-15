package agentloop

import (
	"encoding/json"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestCompactModelRequestEvidence_Scenarios(t *testing.T) {
	largeBody := strings.Repeat("alpha-beta-gamma-", 400)
	var msgs []model.Message
	msgs = append(msgs, model.Message{Role: "system", Content: "system prompt instructions"})
	for i := 0; i < 40; i++ {
		msgs = append(msgs, model.Message{Role: "user", Content: largeBody})
	}
	msgs = append(msgs, model.Message{Role: "tool", Content: strings.Repeat("日", 500)})

	tools := make([]map[string]any, 0, 20)
	for i := 0; i < 20; i++ {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "tool_" + string(rune('a'+i)),
				"description": largeBody,
				"parameters":  map[string]any{"type": "object", "properties": map[string]any{"arg": map[string]any{"type": "string"}}},
			},
		})
	}

	req := model.ChatRequest{
		Model:               "ember-1.1",
		Messages:            msgs,
		Tools:               tools,
		MaxCompletionTokens: 4096,
	}

	t.Run("compact_default", func(t *testing.T) {
		val := compactModelRequestEvidence(req, "sha256:abc", 7)
		summary, ok := val.(modelRequestEvidenceSummary)
		if !ok {
			t.Fatalf("expected summary type, got %T", val)
		}
		if summary.Format != "compact.v1" || summary.Model != "ember-1.1" || summary.Round != 7 || summary.InputDigest != "sha256:abc" {
			t.Fatalf("unexpected header fields: %+v", summary)
		}
		if summary.MessageCount != len(msgs) || summary.ToolCount != len(tools) || len(summary.ToolNames) != len(tools) {
			t.Fatalf("unexpected counts: %+v", summary)
		}
		if summary.MaxTokens != 4096 || summary.SystemSHA256 == "" || summary.LastMessageRole != "tool" || summary.LastMessageSHA256 == "" {
			t.Fatalf("missing hashes or metadata: %+v", summary)
		}
		if len(summary.LastMessagePreview) > compactRequestPreviewMaxByte || len(summary.LastMessagePreview) == 0 {
			t.Fatalf("unexpected preview length %d", len(summary.LastMessagePreview))
		}
		encoded, err := json.Marshal(summary)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if len(encoded) > 2048 {
			t.Fatalf("compact summary too large: %d bytes", len(encoded))
		}
	})

	t.Run("full_override", func(t *testing.T) {
		t.Setenv(fullRequestEvidenceEnv, "1")
		val := compactModelRequestEvidence(req, "sha256:abc", 1)
		gotReq, ok := val.(model.ChatRequest)
		if !ok {
			t.Fatalf("expected full model.ChatRequest, got %T", val)
		}
		if len(gotReq.Messages) != len(msgs) || len(gotReq.Tools) != len(tools) {
			t.Fatalf("full request altered")
		}
	})
}
