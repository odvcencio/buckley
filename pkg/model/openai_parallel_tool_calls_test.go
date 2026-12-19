package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

const openAIParallelToolArguments = `{"tool_uses":[{"recipient_name":"functions.read_file","parameters":{"path":"pkg/model/provider.go"}},{"recipient_name":"functions.search_text","parameters":{"query":"parallel","limit":3}}]}`

func openAIParallelWrapperCall(name, id string) ToolCall {
	return ToolCall{
		ID:   id,
		Type: "function",
		Function: FunctionCall{
			Name:      name,
			Arguments: openAIParallelToolArguments,
		},
	}
}

func expectedOpenAIParallelToolCalls(wrapperID string) []ToolCall {
	return []ToolCall{
		{
			ID:   wrapperID + "_0",
			Type: "function",
			Function: FunctionCall{
				Name:      "read_file",
				Arguments: `{"path":"pkg/model/provider.go"}`,
			},
		},
		{
			ID:   wrapperID + "_1",
			Type: "function",
			Function: FunctionCall{
				Name:      "search_text",
				Arguments: `{"limit":3,"query":"parallel"}`,
			},
		},
	}
}

func TestExpandOpenAIParallelToolCalls(t *testing.T) {
	got := expandOpenAIParallelToolCalls([]ToolCall{openAIParallelWrapperCall("parallel", "call_parallel")})
	want := expectedOpenAIParallelToolCalls("call_parallel")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expanded calls = %#v, want %#v", got, want)
	}
}

func TestExpandOpenAIMultiToolUseParallelToolCalls(t *testing.T) {
	got := expandOpenAIParallelToolCalls([]ToolCall{openAIParallelWrapperCall("multi_tool_use.parallel", "call_multi")})
	want := expectedOpenAIParallelToolCalls("call_multi")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expanded calls = %#v, want %#v", got, want)
	}
}

func TestExpandOpenAIParallelToolCallsLeavesInvalidCallsUnchanged(t *testing.T) {
	cases := []struct {
		name string
		call ToolCall
	}{
		{
			name: "malformed arguments",
			call: ToolCall{ID: "bad_json", Type: "function", Function: FunctionCall{Name: "parallel", Arguments: `{"tool_uses":[`}},
		},
		{
			name: "empty tool uses",
			call: ToolCall{ID: "empty", Type: "function", Function: FunctionCall{Name: "parallel", Arguments: `{"tool_uses":[]}`}},
		},
		{
			name: "empty recipient name",
			call: ToolCall{ID: "empty_name", Type: "function", Function: FunctionCall{Name: "parallel", Arguments: `{"tool_uses":[{"recipient_name":"","parameters":{}}]}`}},
		},
		{
			name: "non-object parameters",
			call: ToolCall{ID: "array_params", Type: "function", Function: FunctionCall{Name: "parallel", Arguments: `{"tool_uses":[{"recipient_name":"read_file","parameters":[]}]}`}},
		},
		{
			name: "invalid entry leaves whole wrapper unchanged",
			call: ToolCall{ID: "partial", Type: "function", Function: FunctionCall{Name: "parallel", Arguments: `{"tool_uses":[{"recipient_name":"read_file","parameters":{"path":"a"}},{"recipient_name":"","parameters":{}}]}`}},
		},
		{
			name: "ordinary function call",
			call: ToolCall{ID: "ordinary", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: openAIParallelToolArguments}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := []ToolCall{tc.call}
			got := expandOpenAIParallelToolCalls(input)
			if !reflect.DeepEqual(got, input) {
				t.Fatalf("calls changed to %#v, want unchanged %#v", got, input)
			}
		})
	}
}

func openAIResponsesFunctionCallItem(t *testing.T, call ToolCall) json.RawMessage {
	t.Helper()
	item, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   call.ID,
		"name":      call.Function.Name,
		"arguments": call.Function.Arguments,
	})
	if err != nil {
		t.Fatalf("marshal function call item: %v", err)
	}
	return item
}

func TestTranslateOpenAIResponseExpandsParallelToolCalls(t *testing.T) {
	response, err := translateOpenAIResponse(&openAIResponsesResponse{
		Status: "completed",
		Output: []json.RawMessage{openAIResponsesFunctionCallItem(t, openAIParallelWrapperCall("parallel", "call_response"))},
	})
	if err != nil {
		t.Fatalf("translateOpenAIResponse: %v", err)
	}
	got := response.Choices[0].Message.ToolCalls
	want := expectedOpenAIParallelToolCalls("call_response")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("translated calls = %#v, want %#v", got, want)
	}
	if response.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q, want tool_calls", response.Choices[0].FinishReason)
	}
}

func TestParseOpenAIResponsesStreamExpandsParallelToolCalls(t *testing.T) {
	response := &openAIResponsesResponse{
		ID:     "resp_stream",
		Model:  "gpt-6-luna",
		Status: "completed",
		Output: []json.RawMessage{openAIResponsesFunctionCallItem(t, openAIParallelWrapperCall("multi_tool_use.parallel", "call_stream"))},
	}
	event, err := json.Marshal(openAIResponsesStreamEvent{Type: "response.completed", Response: response})
	if err != nil {
		t.Fatalf("marshal completed event: %v", err)
	}
	stream := "data: " + string(event) + "\n\ndata: [DONE]\n\n"
	chunks := make(chan StreamChunk, 1)
	if err := parseOpenAIResponsesStream(context.Background(), strings.NewReader(stream), chunks); err != nil {
		t.Fatalf("parseOpenAIResponsesStream: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("stream chunk count = %d, want 1", len(chunks))
	}
	chunk := <-chunks
	if len(chunk.Choices) != 1 {
		t.Fatalf("stream choices = %#v, want one choice", chunk.Choices)
	}
	got := chunk.Choices[0].Delta.ToolCalls
	want := toStreamDelta(Message{Role: "assistant", ToolCalls: expectedOpenAIParallelToolCalls("call_stream")}).ToolCalls
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stream tool calls = %#v, want %#v", got, want)
	}
	if chunk.Choices[0].FinishReason == nil || *chunk.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("stream finish reason = %v, want tool_calls", chunk.Choices[0].FinishReason)
	}
}

func TestOpenAICompatibleProviderChatCompletionExpandsParallelToolCalls(t *testing.T) {
	wrapper := openAIParallelWrapperCall("parallel", "call_compatible")
	body, err := json.Marshal(ChatResponse{
		ID:    "chatcmpl_parallel",
		Model: "test-model",
		Choices: []Choice{{
			Index: 0,
			Message: Message{
				Role:      "assistant",
				ToolCalls: []ToolCall{wrapper},
			},
			FinishReason: "tool_calls",
		}},
	})
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()

	provider := NewOpenAICompatibleProvider(config.OpenAICompatibleConfig{BaseURL: server.URL}, false)
	provider.httpClient = server.Client()
	response, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "test-model",
		Messages: []Message{{Role: "user", Content: "inspect the code"}},
	})
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	got := response.Choices[0].Message.ToolCalls
	want := expectedOpenAIParallelToolCalls("call_compatible")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compatible calls = %#v, want %#v", got, want)
	}
}
