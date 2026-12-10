package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGoogleProvider_RequestEnforcesMaxOutputTokens(t *testing.T) {
	provider := NewGoogleProvider("test-key", "", false)
	payload, err := provider.toGenerateContentRequest(ChatRequest{
		Model:     "google/gemini-2.0-flash",
		MaxTokens: 321,
		Messages:  []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("toGenerateContentRequest: %v", err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if _, ok := wire["generation_config"]; ok {
		t.Fatalf("request used wrong generation_config key: %s", encoded)
	}
	var generationConfig map[string]int
	if err := json.Unmarshal(wire["generationConfig"], &generationConfig); err != nil {
		t.Fatalf("decode generationConfig: %v (request %s)", err, encoded)
	}
	if got := generationConfig["maxOutputTokens"]; got != 321 {
		t.Fatalf("generationConfig.maxOutputTokens = %d, want 321 (request %s)", got, encoded)
	}
}

func TestGoogleProvider_GenerateContentWireUsesSystemInstructionContentAndModelRole(t *testing.T) {
	var requests int32
	handlerErrs := make(chan error, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.URL.Path != "/models/gemini-2.0-flash:generateContent" {
			handlerErrs <- fmt.Errorf("path = %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			handlerErrs <- fmt.Errorf("read body: %w", err)
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var wire struct {
			SystemInstruction *struct {
				Role  string `json:"role,omitempty"`
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"systemInstruction"`
			LegacySystemInstruction json.RawMessage `json:"system_instruction"`
			Contents                []struct {
				Role  string `json:"role"`
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"contents"`
			GenerationConfig struct {
				MaxOutputTokens int `json:"maxOutputTokens"`
			} `json:"generationConfig"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			handlerErrs <- fmt.Errorf("decode request: %w\n%s", err, body)
			http.Error(w, "decode request", http.StatusBadRequest)
			return
		}
		if len(wire.LegacySystemInstruction) != 0 {
			handlerErrs <- fmt.Errorf("request used legacy system_instruction key: %s", body)
		}
		if wire.SystemInstruction == nil {
			handlerErrs <- fmt.Errorf("missing systemInstruction content object: %s", body)
			http.Error(w, "missing systemInstruction", http.StatusBadRequest)
			return
		}
		if wire.SystemInstruction.Role != "" {
			handlerErrs <- fmt.Errorf("systemInstruction.role = %q, want omitted/empty", wire.SystemInstruction.Role)
		}
		systemParts := make([]string, 0, len(wire.SystemInstruction.Parts))
		for _, part := range wire.SystemInstruction.Parts {
			systemParts = append(systemParts, part.Text)
		}
		if strings.Join(systemParts, "|") != "first system|second system" {
			handlerErrs <- fmt.Errorf("systemInstruction parts = %v, want ordered system parts (body %s)", systemParts, body)
		}
		if len(wire.Contents) != 3 {
			handlerErrs <- fmt.Errorf("contents length = %d, want 3 (body %s)", len(wire.Contents), body)
			http.Error(w, "bad contents", http.StatusBadRequest)
			return
		}
		if wire.Contents[0].Role != "user" || wire.Contents[1].Role != "model" || wire.Contents[2].Role != "user" {
			handlerErrs <- fmt.Errorf("content roles = %q/%q/%q, want user/model/user (body %s)", wire.Contents[0].Role, wire.Contents[1].Role, wire.Contents[2].Role, body)
		}
		if len(wire.Contents[1].Parts) == 0 {
			handlerErrs <- fmt.Errorf("model content has no parts (body %s)", body)
			http.Error(w, "missing model parts", http.StatusBadRequest)
			return
		}
		if wire.Contents[1].Parts[0].Text != "prior answer" {
			handlerErrs <- fmt.Errorf("model content = %q, want assistant text as model role", wire.Contents[1].Parts[0].Text)
		}
		if wire.GenerationConfig.MaxOutputTokens != 123 {
			handlerErrs <- fmt.Errorf("maxOutputTokens = %d, want 123", wire.GenerationConfig.MaxOutputTokens)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],
			"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}
		}`)
	}))
	defer server.Close()

	provider := NewGoogleProvider("test-key", server.URL, false)
	_, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:     "google/gemini-2.0-flash",
		MaxTokens: 123,
		Messages: []Message{
			{Role: "system", Content: "first system"},
			{Role: "system", Content: "second system"},
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "prior answer"},
			{Role: "user", Content: "again"},
		},
	})
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	assertNoGoogleHandlerErrors(t, handlerErrs)
	if atomic.LoadInt32(&requests) != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}

func TestGoogleProvider_GenerateContentWireOmitsSystemInstructionWhenAbsent(t *testing.T) {
	handlerErrs := make(chan error, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			handlerErrs <- fmt.Errorf("read body: %w", err)
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(body, &wire); err != nil {
			handlerErrs <- fmt.Errorf("decode request: %w\n%s", err, body)
			http.Error(w, "decode request", http.StatusBadRequest)
			return
		}
		if _, ok := wire["systemInstruction"]; ok {
			handlerErrs <- fmt.Errorf("systemInstruction present without system messages: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],
			"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}
		}`)
	}))
	defer server.Close()

	provider := NewGoogleProvider("test-key", server.URL, false)
	if _, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "google/gemini-2.0-flash",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	assertNoGoogleHandlerErrors(t, handlerErrs)
}

func TestGoogleProvider_CatalogListsCurrentGeminiModels(t *testing.T) {
	provider := NewGoogleProvider("test-key", "", false)
	catalog, err := provider.FetchCatalog()
	if err != nil {
		t.Fatalf("FetchCatalog() error = %v", err)
	}

	wantModels := map[string]struct {
		minContext int
		wantVision bool
		wantTools  bool
	}{
		"google/gemini-4-neon":     {minContext: 1000000, wantVision: true, wantTools: true},
		"google/gemini-4-hydrogen": {minContext: 1000000, wantVision: true, wantTools: true},
		"google/gemini-4-carbon":   {minContext: 1000000, wantVision: true, wantTools: true},
	}

	byID := make(map[string]ModelInfo, len(catalog.Data))
	for _, m := range catalog.Data {
		byID[m.ID] = m
	}

	for id, want := range wantModels {
		info, ok := byID[id]
		if !ok {
			t.Fatalf("missing model %q in google catalog", id)
		}
		if info.ContextLength < want.minContext {
			t.Fatalf("%s ContextLength = %d, want >= %d", id, info.ContextLength, want.minContext)
		}
		if !info.PricingKnown || info.Pricing.Prompt <= 0 || info.Pricing.Completion <= 0 {
			t.Fatalf("%s pricing = %+v (known=%v), want known positive pricing", id, info.Pricing, info.PricingKnown)
		}
		if got := modalityAcceptsImageInput(info.Architecture.Modality); got != want.wantVision {
			t.Fatalf("%s vision = %v (modality %q), want %v", id, got, info.Architecture.Modality, want.wantVision)
		}
		hasTools := containsString(info.SupportedParameters, "tools")
		if hasTools != want.wantTools {
			t.Fatalf("%s tools support = %v (params=%v), want %v", id, hasTools, info.SupportedParameters, want.wantTools)
		}
	}

	if info, err := provider.GetModelInfo("gemini-4-neon"); err != nil || info.ID != "google/gemini-4-neon" {
		t.Fatalf("GetModelInfo(unqualified) = %+v, %v", info, err)
	}
}

func TestGoogleProvider_APIKeySentInHeaderNotQueryString(t *testing.T) {
	handlerErrs := make(chan error, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("key"); got != "" {
			handlerErrs <- fmt.Errorf("API key leaked in query string: %q", r.URL.RawQuery)
		}
		if got := r.Header.Get("x-goog-api-key"); got != "secret-key-123" {
			handlerErrs <- fmt.Errorf("x-goog-api-key header = %q, want secret-key-123", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`)
	}))
	defer server.Close()

	provider := NewGoogleProvider("secret-key-123", server.URL, false)
	provider.httpClient = server.Client()
	if _, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "google/gemini-2.5-flash",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}); err != nil {
		t.Fatalf("ChatCompletion() error = %v", err)
	}
	assertNoGoogleHandlerErrors(t, handlerErrs)
}

func TestGoogleProvider_ToolCallingTranslationRoundTrip(t *testing.T) {
	handlerErrs := make(chan error, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models/gemini-2.5-pro:generateContent" {
			handlerErrs <- fmt.Errorf("path = %s, want /models/gemini-2.5-pro:generateContent", r.URL.Path)
		}
		if r.Header.Get("x-goog-api-key") != "test-key" || r.URL.Query().Get("key") != "" {
			handlerErrs <- fmt.Errorf("auth header/query invalid: header=%q query=%q", r.Header.Get("x-goog-api-key"), r.URL.RawQuery)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			handlerErrs <- fmt.Errorf("read body: %w", err)
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var wire googleRequest
		if err := json.Unmarshal(body, &wire); err != nil {
			handlerErrs <- fmt.Errorf("decode body: %w", err)
			http.Error(w, "decode body", http.StatusBadRequest)
			return
		}
		if len(wire.Tools) != 1 || len(wire.Tools[0].FunctionDeclarations) != 2 {
			handlerErrs <- fmt.Errorf("tools = %+v, want 1 tool block with 2 declarations", wire.Tools)
		} else {
			if wire.Tools[0].FunctionDeclarations[0].Name != "read_file" {
				handlerErrs <- fmt.Errorf("first declaration name = %q, want read_file", wire.Tools[0].FunctionDeclarations[0].Name)
			}
			if _, hasSchema := wire.Tools[0].FunctionDeclarations[0].Parameters["$schema"]; hasSchema {
				handlerErrs <- fmt.Errorf("$schema should be stripped from parameters: %+v", wire.Tools[0].FunctionDeclarations[0].Parameters)
			}
		}
		if wire.ToolConfig == nil || wire.ToolConfig.FunctionCallingConfig == nil || wire.ToolConfig.FunctionCallingConfig.Mode != "AUTO" {
			handlerErrs <- fmt.Errorf("toolConfig = %+v, want mode AUTO", wire.ToolConfig)
		}
		// Expect 3 turns: user -> model(2 functionCalls) -> user(2 merged functionResponses)
		if len(wire.Contents) != 3 {
			handlerErrs <- fmt.Errorf("contents len = %d, want 3 (body: %s)", len(wire.Contents), body)
		} else {
			if wire.Contents[1].Role != "model" || len(wire.Contents[1].Parts) != 2 || wire.Contents[1].Parts[0].FunctionCall == nil {
				handlerErrs <- fmt.Errorf("model turn parts = %+v, want 2 functionCalls", wire.Contents[1].Parts)
			}
			if wire.Contents[2].Role != "user" || len(wire.Contents[2].Parts) != 2 {
				handlerErrs <- fmt.Errorf("tool response turn = %+v, want 2 merged functionResponse parts", wire.Contents[2])
			} else {
				fr0 := wire.Contents[2].Parts[0].FunctionResponse
				fr1 := wire.Contents[2].Parts[1].FunctionResponse
				if fr0 == nil || fr0.Name != "read_file" || fr0.Response["content"] != "package main" {
					handlerErrs <- fmt.Errorf("fr0 = %+v, want read_file JSON object response", fr0)
				}
				if fr1 == nil || fr1.Name != "list_dir" || fr1.Response["result"] != "main.go" {
					handlerErrs <- fmt.Errorf("fr1 = %+v, want recovered list_dir wrapped text response", fr1)
				}
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"responseId":"resp-tool-1",
			"modelVersion":"gemini-2.5-pro",
			"candidates":[{
				"content":{
					"role":"model",
					"parts":[
						{"text":"Checking tests next."},
						{"functionCall":{"id":"fc-3","name":"run_tests","args":{"pkg":"./pkg/model"}}}
					]
				},
				"finishReason":"STOP"
			}],
			"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":30,"totalTokenCount":150,"cachedContentTokenCount":80,"thoughtsTokenCount":12}
		}`)
	}))
	defer server.Close()

	provider := NewGoogleProvider("test-key", server.URL, false)
	provider.httpClient = server.Client()
	resp, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:      "google/gemini-2.5-pro",
		ToolChoice: "auto",
		Tools: []map[string]any{
			{
				"type": "function",
				"function": map[string]any{
					"name":        "read_file",
					"description": "Read a file",
					"parameters": map[string]any{
						"$schema": "https://json-schema.org/draft/2020-12/schema",
						"type":    "object",
						"properties": map[string]any{
							"path": map[string]any{"type": "string"},
						},
					},
				},
			},
			{
				"type": "function",
				"function": map[string]any{
					"name": "list_dir",
				},
			},
		},
		Messages: []Message{
			{Role: "user", Content: "Inspect the repo"},
			{
				Role: "assistant",
				ToolCalls: []ToolCall{
					{ID: "call-1", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: `{"path":"main.go"}`}},
					{ID: "call-2", Type: "function", Function: FunctionCall{Name: "list_dir", Arguments: `{}`}},
				},
			},
			{Role: "tool", ToolCallID: "call-1", Name: "read_file", Content: `{"content":"package main"}`},
			{Role: "tool", ToolCallID: "call-2", Content: "main.go"},
		},
	})
	if err != nil {
		t.Fatalf("ChatCompletion() error = %v", err)
	}
	assertNoGoogleHandlerErrors(t, handlerErrs)

	if len(resp.Choices) != 1 {
		t.Fatalf("choices len = %d, want 1", len(resp.Choices))
	}
	choice := resp.Choices[0]
	if choice.FinishReason != "tool_calls" {
		t.Fatalf("finishReason = %q, want tool_calls", choice.FinishReason)
	}
	if choice.Message.Content != "Checking tests next." {
		t.Fatalf("content = %q, want Checking tests next.", choice.Message.Content)
	}
	if len(choice.Message.ToolCalls) != 1 {
		t.Fatalf("toolCalls len = %d, want 1", len(choice.Message.ToolCalls))
	}
	tc := choice.Message.ToolCalls[0]
	if tc.ID != "fc-3" || tc.Function.Name != "run_tests" || tc.Function.Arguments != `{"pkg":"./pkg/model"}` {
		t.Fatalf("toolCall = %+v", tc)
	}
	if resp.Usage.PromptTokensDetails == nil || resp.Usage.PromptTokensDetails.CachedTokens != 80 {
		t.Fatalf("cached tokens = %+v, want 80", resp.Usage.PromptTokensDetails)
	}
	if resp.Usage.CompletionTokenDetails == nil || resp.Usage.CompletionTokenDetails.ReasoningTokens != 12 {
		t.Fatalf("reasoning tokens = %+v, want 12", resp.Usage.CompletionTokenDetails)
	}
}

func TestGoogleProvider_ChatCompletionStreamSSETextAndToolCalls(t *testing.T) {
	handlerErrs := make(chan error, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models/gemini-2.5-flash:streamGenerateContent" {
			handlerErrs <- fmt.Errorf("path = %s, want streamGenerateContent", r.URL.Path)
		}
		if r.URL.Query().Get("alt") != "sse" {
			handlerErrs <- fmt.Errorf("alt query = %q, want sse", r.URL.Query().Get("alt"))
		}
		if r.URL.Query().Get("key") != "" {
			handlerErrs <- fmt.Errorf("API key leaked in streaming query: %q", r.URL.RawQuery)
		}
		if r.Header.Get("x-goog-api-key") != "stream-key" {
			handlerErrs <- fmt.Errorf("x-goog-api-key = %q, want stream-key", r.Header.Get("x-goog-api-key"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		events := []string{
			`data: {"responseId":"stream-1","modelVersion":"gemini-2.5-flash","candidates":[{"content":{"role":"model","parts":[{"text":"Hello "}]}}]}`,
			`data: {"responseId":"stream-1","modelVersion":"gemini-2.5-flash","candidates":[{"content":{"role":"model","parts":[{"text":"world"},{"functionCall":{"id":"fc-1","name":"lookup","args":{"q":"go"}}}]}}]}`,
			`data: {"responseId":"stream-1","modelVersion":"gemini-2.5-flash","candidates":[{"content":{"role":"model","parts":[]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":25,"candidatesTokenCount":10,"totalTokenCount":35,"cachedContentTokenCount":5}}`,
		}
		for _, ev := range events {
			_, _ = io.WriteString(w, ev+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()

	provider := NewGoogleProvider("stream-key", server.URL, false)
	provider.httpClient = server.Client()

	chunks, errs := provider.ChatCompletionStream(context.Background(), ChatRequest{
		Model:    "google/gemini-2.5-flash",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})

	var (
		gotText   strings.Builder
		gotTools  []ToolCallDelta
		gotFinish string
		gotUsage  *Usage
		chunkCnt  int
	)
	for chunk := range chunks {
		chunkCnt++
		if len(chunk.Choices) > 0 {
			gotText.WriteString(chunk.Choices[0].Delta.Content)
			gotTools = append(gotTools, chunk.Choices[0].Delta.ToolCalls...)
			if chunk.Choices[0].FinishReason != nil {
				gotFinish = *chunk.Choices[0].FinishReason
			}
		}
		if chunk.Usage != nil {
			gotUsage = chunk.Usage
		}
	}
	if err := <-errs; err != nil {
		t.Fatalf("stream error = %v", err)
	}
	assertNoGoogleHandlerErrors(t, handlerErrs)

	if chunkCnt != 3 {
		t.Fatalf("chunk count = %d, want 3 incremental SSE chunks", chunkCnt)
	}
	if gotText.String() != "Hello world" {
		t.Fatalf("streamed text = %q, want 'Hello world'", gotText.String())
	}
	if len(gotTools) != 1 || gotTools[0].ID != "fc-1" || gotTools[0].Function == nil || gotTools[0].Function.Name != "lookup" || gotTools[0].Function.Arguments != `{"q":"go"}` {
		t.Fatalf("streamed tool calls = %+v", gotTools)
	}
	if gotFinish != "tool_calls" {
		t.Fatalf("finishReason = %q, want tool_calls", gotFinish)
	}
	if gotUsage == nil || gotUsage.TotalTokens != 35 || gotUsage.PromptTokensDetails == nil || gotUsage.PromptTokensDetails.CachedTokens != 5 {
		t.Fatalf("usage = %+v, want total=35 cached=5", gotUsage)
	}
}

func TestGoogleResponse_PropagatesMaxTokensFinishReason(t *testing.T) {
	var wire googleResponse
	if err := json.Unmarshal([]byte(`{
		"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]},"finishReason":"MAX_TOKENS"}],
		"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}
	}`), &wire); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	resp, err := wire.toChatResponse("gemini-2.0-flash")
	if err != nil {
		t.Fatalf("toChatResponse: %v", err)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].FinishReason != "length" || !IsTruncatedFinishReason(resp.Choices[0].FinishReason) {
		t.Fatalf("finish reason = %#v, want MAX_TOKENS normalized to length", resp.Choices)
	}
}

func TestGoogleResponse_ExecutionIdentityUsesOutputOnlyFields(t *testing.T) {
	var wire googleResponse
	if err := json.Unmarshal([]byte(`{
		"responseId":"google-response-123",
		"modelVersion":"gemini-2.0-flash-2026-09-05",
		"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}],
		"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}
	}`), &wire); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	resp, err := wire.toChatResponse("gemini-2.0-flash")
	if err != nil {
		t.Fatalf("toChatResponse: %v", err)
	}
	if resp.ID != "google-response-123" {
		t.Fatalf("response ID = %q", resp.ID)
	}
	if resp.ExecutionIdentity == nil {
		t.Fatal("missing execution identity")
	}
	if got := *resp.ExecutionIdentity; got.ResponseID != "google-response-123" || got.ResponseModel != "gemini-2.0-flash-2026-09-05" || got.RequestedModel != "" || got.ProviderID != "" {
		t.Fatalf("identity = %+v", got)
	}
}

func assertNoGoogleHandlerErrors(t *testing.T, errs <-chan error) {
	t.Helper()
	for {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		default:
			return
		}
	}
}

// TestGoogleProvider_ChatCompletionRetriesTransientError proves the
// migration onto the shared ProviderTransport: a transient 429 is retried
// and recovered inside ChatCompletion instead of surfacing to the caller.
func TestGoogleProvider_ChatCompletionRetriesTransientError(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models/gemini-2.0-flash:generateContent" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("key"); got != "" {
			t.Fatalf("key query param = %q, want empty (key must be in header)", got)
		}
		if got := r.Header.Get("x-goog-api-key"); got != "test-key" {
			t.Fatalf("x-goog-api-key header = %q, want test-key", got)
		}
		if atomic.AddInt32(&requests, 1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,"message":"rate limited","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"candidates":[{"content":{"role":"model","parts":[{"text":"recovered"}]}}],
			"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}
		}`)
	}))
	defer server.Close()

	provider := NewGoogleProvider("test-key", server.URL, false)
	provider.httpClient = server.Client()
	provider.transport.SetRetryConfig(RetryConfig{
		MaxRetries:          3,
		MaxRateLimitRetries: 3,
		InitialInterval:     time.Millisecond,
		MaxInterval:         2 * time.Millisecond,
		Multiplier:          2,
	})

	resp, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "google/gemini-2.0-flash",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatCompletion() error = %v, want the transient 429 retried transparently", err)
	}
	if len(resp.Choices) == 0 {
		t.Fatalf("response = %#v", resp)
	}
	if atomic.LoadInt32(&requests) != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
}

func TestGoogleProvider_ChatCompletionStreamRecoversAfterHighDemand(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":503,"message":"This model is currently experiencing high demand.","status":"UNAVAILABLE"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"recovered\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	t.Cleanup(server.Close)
	provider := NewGoogleProvider("test-key", server.URL, false)
	retry := provider.transport.retryConfigOrDefault()
	retry.ServiceUnavailableInitialInterval = time.Millisecond
	provider.transport.SetRetryConfig(retry)

	chunks, errs := provider.ChatCompletionStream(t.Context(), ChatRequest{
		Model: "google/gemini-4-carbon", Messages: []Message{{Role: "user", Content: "hi"}},
	})
	var output strings.Builder
	for chunk := range chunks {
		for _, choice := range chunk.Choices {
			output.WriteString(choice.Delta.Content)
		}
	}
	for err := range errs {
		t.Fatalf("stream after 503: %v", err)
	}
	if requests.Load() != 2 || output.String() != "recovered" {
		t.Fatalf("got %d requests and output %q, want 2 requests and a single recovered response", requests.Load(), output.String())
	}
}

// TestGoogleProvider_ChatCompletionSurfacesStructuredError proves a
// non-retryable error status becomes a structured *APIError instead of the
// prior implementation's plain fmt.Errorf(status, body).
func TestGoogleProvider_ChatCompletionSurfacesStructuredError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":400,"message":"invalid model","status":"INVALID_ARGUMENT"}}`)
	}))
	defer server.Close()

	provider := NewGoogleProvider("test-key", server.URL, false)
	provider.httpClient = server.Client()

	_, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "google/gemini-2.0-flash",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v (%T), want *APIError", err, err)
	}
	if apiErr.StatusCode != http.StatusBadRequest || apiErr.Message != "invalid model" || apiErr.Retryable {
		t.Fatalf("apiErr = %#v", apiErr)
	}
}
