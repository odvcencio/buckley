package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGoogleThinking_MapsEffortToThinkingLevel(t *testing.T) {
	off := false
	include := true
	tests := []struct {
		name  string
		model string
		req   ChatRequest
		want  *googleThinkingConfig
	}{
		{"no reasoning", "gemini-4-neon", ChatRequest{}, nil},
		{"medium", "gemini-4-neon", ChatRequest{Reasoning: &ReasoningConfig{Effort: "medium"}}, &googleThinkingConfig{ThinkingLevel: "medium"}},
		{"xhigh on gemini 4", "gemini-4-neon", ChatRequest{Reasoning: &ReasoningConfig{Effort: "xhigh"}}, &googleThinkingConfig{ThinkingLevel: "xhigh"}},
		{"xhigh before gemini 4", "gemini-3.8-flash", ChatRequest{Reasoning: &ReasoningConfig{Effort: "max"}}, &googleThinkingConfig{ThinkingLevel: "high"}},
		{"disabled asks for low", "gemini-4-neon", ChatRequest{Reasoning: &ReasoningConfig{Enabled: &off}}, &googleThinkingConfig{ThinkingLevel: "low"}},
		{"thoughts requested", "gemini-4-neon", ChatRequest{IncludeReasoning: &include}, &googleThinkingConfig{IncludeThoughts: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := googleThinking(tt.model, tt.req)
			if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
				t.Fatalf("googleThinking() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestGoogleProvider_ReplaysSignedPartsAndCountsThoughts(t *testing.T) {
	var resp googleResponse
	raw := `{"responseId":"r1","candidates":[{"content":{"role":"model","parts":[
		{"text":"weighing it","thought":true},
		{"functionCall":{"name":"get_weather","args":{"city":"Paris"}},"thoughtSignature":"sig-1"}
	]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,"thoughtsTokenCount":30,"totalTokenCount":140}}`
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	chat, err := resp.toChatResponse("gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	msg := chat.Choices[0].Message
	if msg.Reasoning != "weighing it" || messageContentToText(msg.Content) != "" || len(msg.ToolCalls) != 1 {
		t.Fatalf("message = %#v, want the thought as reasoning and one tool call", msg)
	}
	if chat.Usage.CompletionTokens != 40 {
		t.Fatalf("completion tokens = %d, want thoughts billed as output (40)", chat.Usage.CompletionTokens)
	}

	req, err := (&GoogleProvider{}).toGenerateContentRequest(ChatRequest{Model: "google/gemini-4-neon", Messages: []Message{
		{Role: "system", Content: "rules"},
		{Role: "user", Content: "weather?"},
		msg,
		{Role: "tool", ToolCallID: msg.ToolCalls[0].ID, Content: `{"temp_c":14}`},
		{Role: "system", Content: "be brief"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	model := req.Contents[1]
	if model.Role != "model" || len(model.Parts) != 2 || model.Parts[1].ThoughtSignature != "sig-1" {
		t.Fatalf("model turn = %#v, want the signed parts replayed verbatim", model)
	}
	toolTurn := req.Contents[2]
	if toolTurn.Parts[0].FunctionResponse == nil || toolTurn.Parts[0].FunctionResponse.ID != "" {
		t.Fatalf("tool turn = %#v, want the response to answer Gemini's empty call ID", toolTurn)
	}
	if len(req.SystemInstruction.Parts) != 1 || !strings.Contains(toolTurn.Parts[1].Text, "be brief") {
		t.Fatalf("system = %#v, tool turn = %#v; want the later system note in the conversation", req.SystemInstruction, toolTurn)
	}
}

func TestAppendGooglePart_JoinsStreamedTextAndBareSignature(t *testing.T) {
	var stream googlePartStream
	for _, part := range []googlePart{{Text: "Hel"}, {Text: "lo"}, {ThoughtSignature: "sig"}, {Text: "next"}, {Text: ""}} {
		stream.append(part)
	}
	parts := stream.parts
	if len(parts) != 2 || parts[0].Text != "Hello" || parts[0].ThoughtSignature != "sig" || parts[1].Text != "next" {
		t.Fatalf("parts = %#v", parts)
	}
}

func TestAnthropicRequest_LaterSystemMessagesStayInTheConversation(t *testing.T) {
	req, err := (&AnthropicProvider{}).toAnthropicRequest(ChatRequest{Model: "anthropic/claude-haiku-5-5", Messages: []Message{
		{Role: "system", Content: "rules"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
		{Role: "system", Content: "summary so far"},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if req.System != "rules" {
		t.Fatalf("system = %#v, want only the leading system prompt", req.System)
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content[0].Text, "<system-reminder>") || !strings.Contains(last.Content[0].Text, "summary so far") {
		t.Fatalf("last message = %#v, want the note as a user-turn reminder", last)
	}
	if req.MaxTokens != claude5DefaultMaxTokens {
		t.Fatalf("max_tokens = %d, want %d for a Claude 5 model", req.MaxTokens, claude5DefaultMaxTokens)
	}
}

func TestNormalizeModelForProvider_DottedClaudeVersions(t *testing.T) {
	if got := normalizeModelForProvider("anthropic/claude-opus-5.5", "anthropic"); got != "claude-opus-5-5" {
		t.Fatalf("got %q, want claude-opus-5-5", got)
	}
	if got := normalizeModelForProvider("anthropic/claude-opus-5.5", "openrouter"); got != "anthropic/claude-opus-5.5" {
		t.Fatalf("OpenRouter got %q, want the ID unchanged", got)
	}
}

func TestParseOpenAIResponsesStream_StreamsTextThenCompletes(t *testing.T) {
	encrypted := `{"id":"rs_1","type":"reasoning","encrypted_content":"opaque","summary":[]}`
	body := strings.Join([]string{
		`data: {"type":"response.reasoning_summary_text.delta","delta":"plan"}`,
		`data: {"type":"response.output_text.delta","delta":"Hel"}`,
		`data: {"type":"response.output_text.delta","delta":"lo"}`,
		`data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-6-luna","status":"completed","output":[` + encrypted + `,{"type":"message","content":[{"type":"output_text","text":"Hello"}]},{"type":"function_call","call_id":"c1","name":"get_weather","arguments":"{}"}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":4}}}}`,
	}, "\n\n")
	out := make(chan StreamChunk, 10)
	if err := parseOpenAIResponsesStream(context.Background(), strings.NewReader(body), out); err != nil {
		t.Fatal(err)
	}
	close(out)
	acc := NewStreamAccumulator()
	for chunk := range out {
		acc.Add(chunk)
	}
	msg := acc.Message()
	if acc.Content() != "Hello" || acc.Reasoning() != "plan" || len(msg.ToolCalls) != 1 {
		t.Fatalf("content %q reasoning %q tools %d", acc.Content(), acc.Reasoning(), len(msg.ToolCalls))
	}
	if usage := acc.Usage(); usage == nil || usage.PromptTokensDetails.CachedTokens != 4 {
		t.Fatalf("usage = %#v, want the completed response's usage", usage)
	}
	replayed := openAIReasoningItems(msg)
	if len(replayed) != 1 || string(replayed[0]) != encrypted {
		t.Fatalf("replayed reasoning = %s, want the encrypted item", replayed)
	}
	items, err := openAIResponseInputItems([]Message{{Role: "user", Content: "q"}, msg})
	if err != nil {
		t.Fatal(err)
	}
	if string(items[1]) != encrypted {
		t.Fatalf("input items = %s, want the reasoning item ahead of the assistant turn", items)
	}
}

func TestParseOpenAIResponsesStream_ErrorEvent(t *testing.T) {
	body := `data: {"type":"error","error":{"code":"insufficient_quota","message":"no credits"}}`
	err := parseOpenAIResponsesStream(context.Background(), strings.NewReader(body), make(chan StreamChunk, 1))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Retryable || !strings.Contains(apiErr.Message, "no credits") {
		t.Fatalf("error = %#v, want a final APIError naming the cause", err)
	}
}

func TestApplyOpenAICompatiblePromptCache_CapsBreakpoints(t *testing.T) {
	parts := func(texts ...string) []ContentPart {
		out := make([]ContentPart, len(texts))
		for i, text := range texts {
			out[i] = ContentPart{Type: "text", Text: text}
		}
		return out
	}
	messages := []Message{
		{Role: "system", Content: []ContentPart{{Type: "text", Text: "sys", CacheControl: &CacheControl{Type: "ephemeral"}}}},
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "ctx", CacheControl: &CacheControl{Type: "ephemeral"}}}},
		{Role: "user", Content: parts("a", "b", "c")},
		{Role: "assistant", Content: "x"},
		{Role: "user", Content: parts("d", "e")},
		{Role: "assistant", Content: "y"},
	}
	out := applyOpenAICompatiblePromptCache(messages, &PromptCache{Enabled: true, TailMessages: 4})
	if got := countCacheBreakpoints(out); got != maxCacheBreakpoints {
		t.Fatalf("breakpoints = %d, want %d", got, maxCacheBreakpoints)
	}
	last := out[len(out)-1].Content.([]ContentPart)
	if last[0].CacheControl == nil {
		t.Fatal("the newest message lost its breakpoint")
	}
	multi := out[4].Content.([]ContentPart)
	if multi[0].CacheControl != nil || multi[1].CacheControl == nil {
		t.Fatalf("parts = %#v, want one breakpoint on the last text part", multi)
	}
}

type blockingBody struct{ closed chan struct{} }

func (b *blockingBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, errors.New("use of closed connection")
}

func (b *blockingBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

func TestIdleTimeoutBody_ClosesAStalledStream(t *testing.T) {
	body := newIdleTimeoutBody(&blockingBody{closed: make(chan struct{})}, 20*time.Millisecond)
	defer body.Close()
	_, err := io.ReadAll(body)
	if !errors.Is(err, errStreamIdle) || !isRetryableError(err) {
		t.Fatalf("error = %v, want a retryable idle timeout", err)
	}
}

func TestReasoningText_FallsBackToDetails(t *testing.T) {
	msg := Message{ReasoningDetails: []ReasoningDetail{{Type: "reasoning.summary", Summary: "first"}, {Type: "reasoning.encrypted", Data: "opaque"}, {Type: "reasoning.text", Text: "second"}}}
	if got := ReasoningText(msg); got != "first\n\nsecond" {
		t.Fatalf("ReasoningText() = %q", got)
	}
}

func TestRetiredClaudeModel(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-3-5-sonnet":          true,
		"claude-haiku-4-5-20251001":  true,
		"claude-opus-4-8":            true,
		"claude-opus-5":              true,
		"claude-sonnet-5":            true,
		"claude-fable-5-1":           true,
		"claude-opus-5-5":            false,
		"claude-sonnet-5-5":          false,
		"claude-haiku-5-5":           false,
		"claude-fable-5-2":           false,
		"claude-opus-6":              false,
		"claude-sonnet-5-5-20260928": false,
		"claude-nova-1":              false,
	} {
		if got := retiredClaudeModel(model); got != want {
			t.Errorf("retiredClaudeModel(%q) = %v, want %v", model, got, want)
		}
	}
	if _, err := (&AnthropicProvider{}).toAnthropicRequest(ChatRequest{Model: "anthropic/claude-opus-4-8"}, false); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("error = %v, want a retired-model refusal", err)
	}
}

func TestGoogleProvider_GenerateImage(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/models/gemini-nano-banana-3:generateContent") {
			t.Errorf("path = %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[
			{"text":"sketching","thought":true},
			{"text":"Here it is."},
			{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}
		]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1290,"totalTokenCount":1300}}`)
	}))
	defer server.Close()
	provider := NewGoogleProvider("key", server.URL, false)
	resp, err := provider.GenerateImage(context.Background(), ImageRequest{
		Model: DefaultImageModel, Prompt: "a banana", References: []string{"data:image/png;base64,aGk="},
		AspectRatio: "16:9", Size: "2k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Images) != 1 || string(resp.Images[0].Data) != "hello" || resp.Text != "Here it is." || resp.Usage.CompletionTokens != 1290 {
		t.Fatalf("response = %+v", resp)
	}
	cfg := body["generationConfig"].(map[string]any)
	image := cfg["imageConfig"].(map[string]any)
	if image["aspectRatio"] != "16:9" || image["imageSize"] != "2K" || len(cfg["responseModalities"].([]any)) != 2 {
		t.Fatalf("generationConfig = %v", cfg)
	}
	parts := body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if len(parts) != 2 || parts[1].(map[string]any)["inlineData"] == nil {
		t.Fatalf("parts = %v, want the prompt and the reference image", parts)
	}
	if info, err := provider.GetModelInfo(DefaultImageModel); err != nil || !info.PricingKnown || containsString(info.SupportedParameters, "tools") {
		t.Fatalf("image model info = %+v, %v; want priced and without tools", info, err)
	}
}

func TestProviderRequests_SystemReminderBeforeUserKeepsTurnsAlternating(t *testing.T) {
	messages := []Message{
		{Role: "system", Content: "rules"},
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "reply"},
		{Role: "system", Content: "summary"},
		{Role: "user", Content: "second"},
	}
	anth, err := (&AnthropicProvider{}).toAnthropicRequest(ChatRequest{Model: "anthropic/claude-haiku-5-5", Messages: messages}, false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(anth.Messages); i++ {
		if anth.Messages[i].Role == anth.Messages[i-1].Role {
			t.Fatalf("anthropic turns %d and %d are both %s: %#v", i-1, i, anth.Messages[i].Role, anth.Messages)
		}
	}
	if last := anth.Messages[len(anth.Messages)-1]; len(last.Content) != 2 || last.Content[1].Text != "second" {
		t.Fatalf("last anthropic turn = %#v, want the reminder and the question together", last)
	}
	google, err := (&GoogleProvider{}).toGenerateContentRequest(ChatRequest{Model: "google/gemini-4-neon", Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(google.Contents); i++ {
		if google.Contents[i].Role == google.Contents[i-1].Role {
			t.Fatalf("gemini turns %d and %d are both %s", i-1, i, google.Contents[i].Role)
		}
	}
}

func TestApplyOpenAICompatiblePromptCache_PrefersSystemPromptOverOldTail(t *testing.T) {
	marked := func(text string) []ContentPart {
		return []ContentPart{{Type: "text", Text: text, CacheControl: &CacheControl{Type: "ephemeral"}}}
	}
	messages := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: marked("ctx-1")},
		{Role: "user", Content: []any{map[string]any{"type": "text", "text": "ctx-2", "cache_control": map[string]any{"type": "ephemeral"}}}},
		{Role: "assistant", Content: "a"},
		{Role: "user", Content: "q"},
	}
	out := applyOpenAICompatiblePromptCache(messages, &PromptCache{Enabled: true, SystemMessages: 1, TailMessages: 2})
	if got := countCacheBreakpoints(out); got != maxCacheBreakpoints {
		t.Fatalf("breakpoints = %d, want %d (the []any mark counts)", got, maxCacheBreakpoints)
	}
	if !contentHasCacheControl(out[0].Content) || !contentHasCacheControl(out[4].Content) || contentHasCacheControl(out[3].Content) {
		t.Fatalf("marks: system %v, newest %v, older tail %v; want system and newest only",
			contentHasCacheControl(out[0].Content), contentHasCacheControl(out[4].Content), contentHasCacheControl(out[3].Content))
	}
}
