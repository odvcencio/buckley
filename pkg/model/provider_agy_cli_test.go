package model

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/telemetry"
)

func TestAgyCLIProvider_ChatCompletionFlagsAndUsage(t *testing.T) {
	tests := []struct {
		name           string
		cfg            config.AgyConfig
		sandbox        config.SandboxConfig
		approval       config.ApprovalConfig
		req            ChatRequest
		wantSubseq     [][]string
		wantPresent    []string
		wantAbsent     []string
		wantJSONSchema string
	}{
		{
			name: "model_effort_mode_sandbox_schema",
			cfg: config.AgyConfig{
				Command: "/usr/local/bin/agy",
				Mode:    "accept-edits",
				Sandbox: true,
			},
			sandbox:  config.SandboxConfig{Mode: "workspace"},
			approval: config.ApprovalConfig{Mode: "safe"},
			req: ChatRequest{
				Model:     "agy/gemini-4-neon-high",
				Reasoning: &ReasoningConfig{Effort: "xhigh"},
				ResponseFormat: map[string]any{
					"type": "json_schema",
					"json_schema": map[string]any{
						"name":   "status",
						"schema": map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
					},
				},
				Messages: []Message{
					{Role: "system", Content: "be concise"},
					{Role: "user", Content: "ping"},
				},
			},
			wantSubseq: [][]string{
				{"--output-format", "stream-json"},
				{"--model", "gemini-4-neon-high"},
				{"--effort", "xhigh"},
				{"--mode", "accept-edits"},
			},
			wantPresent:    []string{"--sandbox"},
			wantAbsent:     []string{"--dangerously-skip-permissions", "--disable-slash-commands", "--settings"},
			wantJSONSchema: `{"properties":{"ok":{"type":"boolean"}},"type":"object"}`,
		},
		{
			name:     "default_and_yolo_approval",
			cfg:      config.AgyConfig{Command: "agy"},
			sandbox:  config.SandboxConfig{Mode: "workspace"},
			approval: config.ApprovalConfig{Mode: "yolo"},
			req: ChatRequest{
				Model:    "agy/default",
				Messages: []Message{{Role: "user", Content: "hello"}},
			},
			wantPresent: []string{"--disable-slash-commands", "--dangerously-skip-permissions"},
			wantAbsent:  []string{"--model", "--sandbox", "--effort", "--json-schema", "--mode", "--settings"},
		},
		{
			name:     "auto_model_omits_model_flag_and_readonly_forces_plan",
			cfg:      config.AgyConfig{Command: "agy", Mode: "auto"},
			sandbox:  config.SandboxConfig{Mode: "workspace"},
			approval: config.ApprovalConfig{Mode: "yolo"},
			req: ChatRequest{
				Model:    "agy/auto",
				Metadata: map[string]string{RequestMetadataReadOnly: "true"},
				Messages: []Message{{Role: "user", Content: "inspect"}},
			},
			wantSubseq:  [][]string{{"--mode", "plan"}},
			wantPresent: []string{"--settings"},
			wantAbsent:  []string{"--model", "--dangerously-skip-permissions", "--disable-slash-commands"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := NewAgyCLIProvider(tt.cfg, tt.sandbox, tt.approval)
			hub := telemetry.NewHub()
			defer hub.Close()
			provider.SetTelemetry(hub)

			var got AgyCLICommand
			provider.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
				got = cmd
				lines := []string{
					`{"event":"init","conversation_id":"conv-1","init":{"model":"gemini-4-neon-high","cwd":"/tmp"}}`,
					`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"OK"}}`,
					`{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"OK\n","structured_output":{"ok":true},"usage":{"input_tokens":15508,"output_tokens":19,"thinking_tokens":17,"cache_read_tokens":2048,"total_tokens":15527}}}`,
				}
				for _, line := range lines {
					if cmd.OnStdoutLine != nil {
						cmd.OnStdoutLine([]byte(line))
					}
				}
				return AgyCLICommandResult{Stdout: []byte(strings.Join(lines, "\n"))}, nil
			}

			resp, err := provider.ChatCompletion(context.Background(), tt.req)
			if err != nil {
				t.Fatalf("ChatCompletion: %v", err)
			}
			if provider.ID() != "agy" {
				t.Fatalf("ID() = %q, want agy", provider.ID())
			}
			if argAfter(got.Args, "--print") == "" {
				t.Fatalf("missing --print prompt in args: %v", got.Args)
			}
			for _, subseq := range tt.wantSubseq {
				if !containsSubsequence(got.Args, subseq) {
					t.Fatalf("args %v missing subsequence %v", got.Args, subseq)
				}
			}
			for _, flag := range tt.wantPresent {
				if !containsArgs(got.Args, flag) {
					t.Fatalf("args %v missing flag %q", got.Args, flag)
				}
			}
			for _, flag := range tt.wantAbsent {
				if containsArgs(got.Args, flag) {
					t.Fatalf("args %v unexpectedly included flag %q", got.Args, flag)
				}
			}
			if tt.wantJSONSchema != "" {
				gotSchema := argAfter(got.Args, "--json-schema")
				if gotSchema != tt.wantJSONSchema {
					t.Fatalf("--json-schema = %q, want %q", gotSchema, tt.wantJSONSchema)
				}
				if resp.Choices[0].Message.Content != `{"ok":true}` {
					t.Fatalf("structured content = %q, want {\"ok\":true}", resp.Choices[0].Message.Content)
				}
			} else if resp.Choices[0].Message.Content != "OK" {
				t.Fatalf("content = %q, want OK", resp.Choices[0].Message.Content)
			}

			if resp.ID != "conv-1" {
				t.Fatalf("response ID = %q, want conv-1", resp.ID)
			}
			if !resp.UsagePresent {
				t.Fatal("UsagePresent = false, want true")
			}
			if resp.Usage.PromptTokens != 15508 || resp.Usage.CompletionTokens != 19 || resp.Usage.TotalTokens != 15527 {
				t.Fatalf("usage = %+v", resp.Usage)
			}
			if resp.Usage.CompletionTokenDetails == nil || resp.Usage.CompletionTokenDetails.ReasoningTokens != 17 {
				t.Fatalf("reasoning tokens = %+v, want 17", resp.Usage.CompletionTokenDetails)
			}
			if resp.Usage.PromptTokensDetails == nil || resp.Usage.PromptTokensDetails.CachedTokens != 2048 {
				t.Fatalf("cached tokens = %+v, want 2048", resp.Usage.PromptTokensDetails)
			}
		})
	}
}

func TestAgyCLIProvider_ChatCompletionStreamEmitsIncrementalDeltas(t *testing.T) {
	provider := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	provider.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		lines := []string{
			`{"event":"init","conversation_id":"conv-stream","init":{"model":"gemini-4-neon-high"}}`,
			`{"event":"step_update","step_update":{"conversation_id":"conv-stream","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hello "}}`,
			`{"event":"step_update","step_update":{"conversation_id":"conv-stream","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"world!"}}`,
			`{"event":"result","result":{"conversation_id":"conv-stream","status":"SUCCESS","response":"Hello world!\n","usage":{"input_tokens":100,"output_tokens":12,"thinking_tokens":5,"cache_read_tokens":40,"total_tokens":112}}}`,
		}
		for _, line := range lines {
			cmd.OnStdoutLine([]byte(line))
		}
		return AgyCLICommandResult{Stdout: []byte(strings.Join(lines, "\n"))}, nil
	}

	chunks, errs := provider.ChatCompletionStream(context.Background(), ChatRequest{
		Model:    "agy/gemini-4-neon-high",
		Messages: []Message{{Role: "user", Content: "greet"}},
	})

	var gotDeltas []string
	var finalChunk *StreamChunk
	for chunk := range chunks {
		c := chunk
		if len(c.Choices) > 0 && c.Choices[0].Delta.Content != "" {
			gotDeltas = append(gotDeltas, c.Choices[0].Delta.Content)
		}
		if len(c.Choices) > 0 && c.Choices[0].FinishReason != nil {
			finalChunk = &c
		}
	}
	if err := <-errs; err != nil {
		t.Fatalf("stream error: %v", err)
	}

	if len(gotDeltas) != 2 || gotDeltas[0] != "Hello " || gotDeltas[1] != "world!" {
		t.Fatalf("deltas = %q, want [\"Hello \" \"world!\"]", gotDeltas)
	}
	if finalChunk == nil || finalChunk.ID != "conv-stream" || finalChunk.Choices[0].FinishReason == nil || *finalChunk.Choices[0].FinishReason != "stop" {
		t.Fatalf("unexpected final chunk: %+v", finalChunk)
	}
	if finalChunk.Usage == nil || finalChunk.Usage.PromptTokens != 100 || finalChunk.Usage.CompletionTokens != 12 || finalChunk.Usage.TotalTokens != 112 {
		t.Fatalf("unexpected final usage: %+v", finalChunk.Usage)
	}
	if finalChunk.Usage.CompletionTokenDetails == nil || finalChunk.Usage.CompletionTokenDetails.ReasoningTokens != 5 {
		t.Fatalf("reasoning tokens = %+v, want 5", finalChunk.Usage.CompletionTokenDetails)
	}
	if finalChunk.Usage.PromptTokensDetails == nil || finalChunk.Usage.PromptTokensDetails.CachedTokens != 40 {
		t.Fatalf("cached tokens = %+v, want 40", finalChunk.Usage.PromptTokensDetails)
	}
}

func TestAgyCLIProvider_ChatCompletionStreamFallbackWhenNoDeltas(t *testing.T) {
	provider := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	provider.runner = func(_ context.Context, _ AgyCLICommand) (AgyCLICommandResult, error) {
		return AgyCLICommandResult{
			Stdout: []byte(`{"event":"result","result":{"conversation_id":"conv-nodelta","status":"SUCCESS","response":"Final only\n"}}`),
		}, nil
	}

	chunks, errs := provider.ChatCompletionStream(context.Background(), ChatRequest{
		Model:    "agy/default",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})

	var content strings.Builder
	var gotUsage *Usage
	for chunk := range chunks {
		if len(chunk.Choices) > 0 {
			content.WriteString(chunk.Choices[0].Delta.Content)
		}
		if chunk.Usage != nil {
			gotUsage = chunk.Usage
		}
	}
	if err := <-errs; err != nil {
		t.Fatalf("stream error: %v", err)
	}
	if content.String() != "Final only" {
		t.Fatalf("content = %q, want Final only", content.String())
	}
	if gotUsage == nil || !gotUsage.Estimated {
		t.Fatalf("expected estimated usage fallback, got %+v", gotUsage)
	}
}

func TestAgyCLIProvider_DurableThreadResumeAndStaleFallback(t *testing.T) {
	store := &fakeProviderThreadStore{threads: make(map[string]string)}
	provider := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	provider.SetProviderThreadStore(store)

	calls := 0
	provider.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		calls++
		prompt := argAfter(cmd.Args, "--print")
		switch calls {
		case 1:
			if containsArgs(cmd.Args, "--conversation") {
				t.Fatalf("initial turn unexpectedly passed --conversation: %v", cmd.Args)
			}
			return AgyCLICommandResult{
				Stdout: []byte(strings.Join([]string{
					`{"event":"init","conversation_id":"conv-1"}`,
					`{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"first answer"}}`,
				}, "\n")),
			}, nil
		case 2:
			if gotConv := argAfter(cmd.Args, "--conversation"); gotConv != "conv-1" {
				t.Fatalf("second turn --conversation = %q, want conv-1", gotConv)
			}
			if strings.Contains(prompt, "hello") || strings.Contains(prompt, "first answer") || !strings.Contains(prompt, "follow up") {
				t.Fatalf("resume prompt replayed old transcript: %q", prompt)
			}
			return AgyCLICommandResult{
				Stdout: []byte(`{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"second answer"}}`),
			}, nil
		case 3:
			// Simulate stale conversation error on resume
			if gotConv := argAfter(cmd.Args, "--conversation"); gotConv != "conv-1" {
				t.Fatalf("third turn --conversation = %q, want conv-1", gotConv)
			}
			return AgyCLICommandResult{
				Stderr: []byte("error: conversation not found"),
			}, errors.New("exit status 1")
		case 4:
			// Stale retry must omit --conversation and replay full transcript
			if containsArgs(cmd.Args, "--conversation") {
				t.Fatalf("stale fallback unexpectedly passed --conversation: %v", cmd.Args)
			}
			if !strings.Contains(prompt, "hello") || !strings.Contains(prompt, "third turn") {
				t.Fatalf("stale fallback did not replay full transcript: %q", prompt)
			}
			return AgyCLICommandResult{
				Stdout: []byte(strings.Join([]string{
					`{"event":"init","conversation_id":"conv-2"}`,
					`{"event":"result","result":{"conversation_id":"conv-2","status":"SUCCESS","response":"recovered answer"}}`,
				}, "\n")),
			}, nil
		default:
			t.Fatalf("unexpected runner call #%d", calls)
			return AgyCLICommandResult{}, nil
		}
	}

	first, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:     "agy/default",
		SessionID: "sess-1",
		Messages:  []Message{{Role: "user", Content: "hello"}},
	})
	if err != nil || first.ID != "conv-1" {
		t.Fatalf("first turn = %+v, err = %v", first, err)
	}

	second, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:     "agy/default",
		SessionID: "sess-1",
		Messages: []Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "first answer"},
			{Role: "user", Content: "follow up"},
		},
	})
	if err != nil || second.Choices[0].Message.Content != "second answer" {
		t.Fatalf("second turn = %+v, err = %v", second, err)
	}

	// Simulate restart with fresh provider instance backed by same thread store.
	restarted := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	restarted.SetProviderThreadStore(store)
	restarted.runner = provider.runner

	third, err := restarted.ChatCompletion(context.Background(), ChatRequest{
		Model:     "agy/default",
		SessionID: "sess-1",
		Messages: []Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "second answer"},
			{Role: "user", Content: "third turn"},
		},
	})
	if err != nil {
		t.Fatalf("third turn (stale retry) failed: %v", err)
	}
	if third.ID != "conv-2" || third.Choices[0].Message.Content != "recovered answer" {
		t.Fatalf("third turn = %+v", third)
	}
	if calls != 4 {
		t.Fatalf("runner calls = %d, want 4", calls)
	}
	if got := store.threads["sess-1\x00agy"]; got != "conv-2" {
		t.Fatalf("persisted thread = %q, want conv-2", got)
	}
}

func TestAgyCLIProvider_ErrorAndCanceledStatuses(t *testing.T) {
	tests := []struct {
		name    string
		result  AgyCLICommandResult
		runErr  error
		wantErr string
	}{
		{
			name: "result_status_error",
			result: AgyCLICommandResult{
				Stdout: []byte(`{"event":"result","result":{"conversation_id":"c1","status":"ERROR","error":"quota exceeded"}}`),
			},
			wantErr: "quota exceeded",
		},
		{
			name: "result_status_canceled",
			result: AgyCLICommandResult{
				Stdout: []byte(`{"event":"result","result":{"conversation_id":"c1","status":"CANCELED","response":"aborted by user"}}`),
			},
			wantErr: "CANCELED",
		},
		{
			name: "process_exit_error_with_stderr",
			result: AgyCLICommandResult{
				Stderr: []byte("auth token expired"),
			},
			runErr:  errors.New("exit status 1"),
			wantErr: "auth token expired",
		},
		{
			name:    "empty_response",
			result:  AgyCLICommandResult{Stdout: []byte(`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":""}}`)},
			wantErr: "empty response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
			provider.runner = func(_ context.Context, _ AgyCLICommand) (AgyCLICommandResult, error) {
				return tt.result, tt.runErr
			}

			if _, err := provider.ChatCompletion(context.Background(), ChatRequest{
				Model:    "agy/default",
				Messages: []Message{{Role: "user", Content: "hi"}},
			}); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ChatCompletion error = %v, want substring %q", err, tt.wantErr)
			}

			chunks, errs := provider.ChatCompletionStream(context.Background(), ChatRequest{
				Model:    "agy/default",
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			for range chunks {
			}
			if err := <-errs; err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ChatCompletionStream error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestAgyCLIProvider_FetchCatalogDynamicAndCached(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	calls := 0
	provider := NewAgyCLIProvider(config.AgyConfig{
		Command: "agy",
		Models:  []string{"custom-model"},
	}, config.SandboxConfig{}, config.ApprovalConfig{})
	provider.now = func() time.Time { return now }
	provider.catalogTTL = time.Minute
	provider.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		calls++
		if len(cmd.Args) != 1 || cmd.Args[0] != "models" {
			t.Fatalf("unexpected catalog command args: %v", cmd.Args)
		}
		stdout := strings.Join([]string{
			"Fetching available models...",
			"gemini-4-neon-high\tGemini 4 Neon (High)",
			"claude-opus-5-5-high\tClaude Opus 5.5 (High)",
		}, "\n")
		return AgyCLICommandResult{Stdout: []byte(stdout)}, nil
	}

	catalog, err := provider.FetchCatalog()
	if err != nil {
		t.Fatalf("FetchCatalog: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	wantIDs := []string{"agy/default", "agy/gemini-4-neon-high", "agy/claude-opus-5-5-high", "agy/custom-model"}
	if len(catalog.Data) != len(wantIDs) {
		t.Fatalf("catalog size = %d, want %d: %+v", len(catalog.Data), len(wantIDs), catalog.Data)
	}
	for i, want := range wantIDs {
		if catalog.Data[i].ID != want {
			t.Fatalf("catalog[%d].ID = %q, want %q", i, catalog.Data[i].ID, want)
		}
	}
	if catalog.Data[1].Name != "Gemini 4 Neon (High)" {
		t.Fatalf("catalog[1].Name = %q, want Gemini 4 Neon (High)", catalog.Data[1].Name)
	}

	// Second call within TTL uses cache
	if _, err := provider.FetchCatalog(); err != nil {
		t.Fatalf("cached FetchCatalog: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls after cache hit = %d, want 1", calls)
	}

	// Advance past TTL -> refreshes
	now = now.Add(2 * time.Minute)
	if _, err := provider.FetchCatalog(); err != nil {
		t.Fatalf("refreshed FetchCatalog: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls after TTL expiry = %d, want 2", calls)
	}

	info, err := provider.GetModelInfo("gemini-4-neon-high")
	if err != nil || info.ID != "agy/gemini-4-neon-high" {
		t.Fatalf("GetModelInfo = %+v, err = %v", info, err)
	}
	for _, param := range info.SupportedParameters {
		if param == "tools" || param == "functions" {
			t.Fatalf("agy model should not advertise OpenAI-style tool calling: %v", info.SupportedParameters)
		}
	}
}

func TestAgyCLIProvider_FetchCatalogFallbackWhenCLIUnavailable(t *testing.T) {
	provider := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	provider.runner = func(_ context.Context, _ AgyCLICommand) (AgyCLICommandResult, error) {
		return AgyCLICommandResult{}, errors.New("executable file not found in $PATH")
	}

	catalog, err := provider.FetchCatalog()
	if err != nil {
		t.Fatalf("FetchCatalog fallback error: %v", err)
	}
	wantFallback := []string{
		"agy/default",
		"agy/gemini-4-neon-high",
		"agy/gemini-4-neon-xhigh",
		"agy/gemini-4-carbon-high",
		"agy/gemini-4-hydrogen-high",
		"agy/claude-opus-5-5-high",
		"agy/claude-sonnet-5-5-high",
	}
	gotSet := make(map[string]bool, len(catalog.Data))
	for _, m := range catalog.Data {
		gotSet[m.ID] = true
	}
	for _, want := range wantFallback {
		if !gotSet[want] {
			t.Fatalf("fallback catalog missing %q: %+v", want, catalog.Data)
		}
	}
}

func TestAgyJSONSchemaArg(t *testing.T) {
	tests := []struct {
		name   string
		format map[string]any
		want   string
	}{
		{name: "nil", format: nil, want: ""},
		{name: "json_object", format: map[string]any{"type": "json_object"}, want: `{"type":"object"}`},
		{
			name: "json_schema_nested",
			format: map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name":   "reply",
					"schema": map[string]any{"type": "object"},
				},
			},
			want: `{"type":"object"}`,
		},
		{
			name: "json_schema_raw_string",
			format: map[string]any{
				"type":        "json_schema",
				"json_schema": `{"type":"object","required":["ok"]}`,
			},
			want: `{"type":"object","required":["ok"]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := agyJSONSchemaArg(tt.format)
			if tt.want == "" {
				if got != "" {
					t.Fatalf("got %q, want empty", got)
				}
				return
			}
			var gotVal, wantVal any
			if err := json.Unmarshal([]byte(got), &gotVal); err != nil {
				t.Fatalf("invalid json %q: %v", got, err)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantVal); err != nil {
				t.Fatalf("invalid want json: %v", err)
			}
			gotNorm, _ := json.Marshal(gotVal)
			wantNorm, _ := json.Marshal(wantVal)
			if string(gotNorm) != string(wantNorm) {
				t.Fatalf("schema = %s, want %s", gotNorm, wantNorm)
			}
		})
	}
}

func TestAgyReadOnlyArgsGrantOnlyReads(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{Mode: "yolo"})
	root := t.TempDir()
	extra := t.TempDir()
	t.Chdir(root)
	wd, _ := os.Getwd()
	req := ChatRequest{Metadata: map[string]string{
		RequestMetadataReadOnly:  "true",
		RequestMetadataReadRoots: extra,
	}}
	args := p.buildExecArgs(req, "hi", "")
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(argAfter(args, "--settings")), &settings); err != nil {
		t.Fatalf("settings not JSON: %v (%v)", err, args)
	}
	want := []string{"read_file(" + wd + ")", "read_file(" + wd + "/**)", "read_file(" + extra + ")", "read_file(" + extra + "/**)"}
	if strings.Join(settings.Permissions.Allow, "|") != strings.Join(want, "|") {
		t.Fatalf("allow = %v, want %v", settings.Permissions.Allow, want)
	}
	for _, rule := range settings.Permissions.Allow {
		if !strings.HasPrefix(rule, "read_file(") {
			t.Fatalf("non-read rule %q granted in read-only mode", rule)
		}
	}
	if containsArgs(args, "--dangerously-skip-permissions") || containsArgs(args, "--disable-slash-commands") {
		t.Fatalf("unexpected flags in %v", args)
	}
	if !containsSubsequence(args, []string{"--mode", "plan"}) {
		t.Fatalf("missing --mode plan: %v", args)
	}
}

func TestAgyWritableArgsOmitSettings(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{Mode: "safe"})
	args := p.buildExecArgs(ChatRequest{}, "hi", "")
	if containsArgs(args, "--settings") || containsArgs(args, "--mode") {
		t.Fatalf("writable args = %v", args)
	}
	if !containsArgs(args, "--disable-slash-commands") {
		t.Fatalf("slash commands should stay disabled without a mode: %v", args)
	}
}

func TestAgyDeniedActionsBecomeError(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	hint := `jetski: no output produced — a tool required the "read_file" permission that headless mode cannot prompt for, so it was auto-denied. Add an allow-rule.`
	p.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		line := `{"event":"result","result":{"status":"SUCCESS","response":"","denied_actions":[{"action":"read_file","display_name":"ReadFile"},{"action":"run_command","display_name":"RunCommand"}]}}`
		if cmd.OnStdoutLine != nil {
			cmd.OnStdoutLine([]byte(line))
		}
		return AgyCLICommandResult{Stdout: []byte(line), Stderr: []byte("warning: x\n" + hint + "\n")}, nil
	}
	_, err := p.ChatCompletion(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "x"}}})
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"auto-denied", "read_file, run_command", "allow-rule"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "empty response\n") || err.Error() == "agy CLI returned an empty response" {
		t.Fatalf("generic error: %v", err)
	}
}

func TestAgyEmptyWithoutDenialKeepsEmptyError(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	p.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		return AgyCLICommandResult{Stdout: []byte(`{"event":"result","result":{"status":"SUCCESS","response":""}}`)}, nil
	}
	_, err := p.ChatCompletion(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "x"}}})
	if err == nil || err.Error() != "agy CLI returned an empty response" {
		t.Fatalf("err = %v", err)
	}
}

func TestAgyPlanModeFromConfigGetsReadGrant(t *testing.T) {
	cases := []struct {
		name    string
		cfg     config.AgyConfig
		sandbox config.SandboxConfig
	}{
		{"agy_mode_plan", config.AgyConfig{Command: "agy", Mode: "plan"}, config.SandboxConfig{}},
		{"readonly_sandbox", config.AgyConfig{Command: "agy"}, config.SandboxConfig{Mode: "read-only"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewAgyCLIProvider(tc.cfg, tc.sandbox, config.ApprovalConfig{Mode: "yolo"})
			args := p.buildExecArgs(ChatRequest{}, "hi", "")
			if !containsSubsequence(args, []string{"--mode", "plan"}) {
				t.Fatalf("missing --mode plan: %v", args)
			}
			if containsArgs(args, "--disable-slash-commands") {
				t.Fatalf("--disable-slash-commands must be off when a mode is set: %v", args)
			}
			settings := argAfter(args, "--settings")
			if !strings.Contains(settings, "read_file(") || strings.Contains(settings, "write_file") || strings.Contains(settings, "command(") {
				t.Fatalf("settings = %q", settings)
			}
		})
	}
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy", Mode: "accept-edits"}, config.SandboxConfig{}, config.ApprovalConfig{})
	if containsArgs(p.buildExecArgs(ChatRequest{}, "hi", ""), "--settings") {
		t.Fatal("accept-edits must not get a read grant")
	}
}
