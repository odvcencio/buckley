package conversation

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestCompactModelMessages_ReplaysGeminiSignaturesAfterCompletedToolCalls(t *testing.T) {
	const task = "Continue the active tool turn."
	const rounds = 5
	messages := []model.Message{
		{Role: "user", Content: "Previous task"},
		{Role: "assistant", Content: strings.Repeat("old evidence ", 2000)},
		{Role: "user", Content: task},
	}
	for i := range rounds {
		callID := fmt.Sprintf("call-%d", i)
		argument := fmt.Sprintf(`{"path":"fixture-%d.go"}`, i)
		parts := fmt.Sprintf(`[{
            "functionCall":{"id":%q,"name":"read_file","args":%s},
            "thoughtSignature":"opaque-%d"
        }]`, callID, argument, i)
		messages = append(messages,
			model.Message{Role: "assistant", ToolCalls: []model.ToolCall{{
				ID: callID, Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: argument},
			}}, ReasoningDetails: []model.ReasoningDetail{{Type: "reasoning.encrypted", Format: "google-gemini-parts-v1", Data: parts}}},
			model.Message{Role: "tool", Name: "read_file", ToolCallID: callID, Content: fmt.Sprintf("result %d", i)},
		)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Contents []struct {
				Parts []struct {
					Text      string `json:"text"`
					Signature string `json:"thoughtSignature"`
					Call      *struct {
						ID   string            `json:"id"`
						Args map[string]string `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode Gemini history: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		active, calls := false, 0
		for _, turn := range body.Contents {
			for _, part := range turn.Parts {
				if part.Text == task {
					active = true
				}
				if !active || part.Call == nil {
					continue
				}
				if part.Signature != fmt.Sprintf("opaque-%d", calls) ||
					part.Call.ID != fmt.Sprintf("call-%d", calls) ||
					part.Call.Args["path"] != fmt.Sprintf("fixture-%d.go", calls) {
					http.Error(w, `{"error":{"message":"missing or altered thought_signature"}}`, http.StatusBadRequest)
					return
				}
				calls++
			}
		}
		if calls != rounds {
			http.Error(w, `{"error":{"message":"active tool turn was split"}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"accepted"}]},"finishReason":"STOP"}]}`)
	}))
	t.Cleanup(server.Close)
	opts := DefaultEfficientContextOptions()
	opts.RecentMessages, opts.KeepReasoningRecent, opts.MaxBytes = 2, 1, 3000
	projected := CompactModelMessages(messages, opts)
	provider := model.NewGoogleProvider("fixture-key", server.URL, false)
	if _, err := provider.ChatCompletion(t.Context(), model.ChatRequest{
		Model: "google/gemini-4-carbon", Messages: projected,
	}); err != nil {
		t.Fatalf("replaying compacted conversation: %v", err)
	}
	if modelMessagesBytes(projected) >= modelMessagesBytes(messages) {
		t.Fatal("previous history was not compacted")
	}
	if !reflect.DeepEqual(projected[len(projected)-1-rounds*2:], messages[2:]) {
		t.Fatal("active signed tool turn changed during projection")
	}
}

func TestSelectCompactionSegments_KeepsSignedTurnTogether(t *testing.T) {
	signature := "fixture-signature"
	transcript := []Message{
		{Role: "user", Content: "Previous task"},
		{Role: "assistant", Content: "Completed answer"},
		{Role: "user", Content: "Current task"},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "first"}}, ReasoningDetails: []model.ReasoningDetail{{Signature: &signature}}},
		{Role: "tool", ToolCallID: "first", Content: "First result"},
		{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "second"}}, ReasoningDetails: []model.ReasoningDetail{{Signature: &signature}}},
		{Role: "tool", ToolCallID: "second", Content: "Second result"},
	}
	summarize, keep, err := selectCompactionSegmentsWithPreserve(transcript, 2)
	if err != nil || !reflect.DeepEqual(summarize, transcript[:2]) || !reflect.DeepEqual(keep, transcript[2:]) {
		t.Fatalf("compact prior turn: summarized=%d kept=%d error=%v", len(summarize), len(keep), err)
	}
}
