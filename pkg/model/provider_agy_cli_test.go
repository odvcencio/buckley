package model

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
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
				Model:     "agy/gemini-4-neon",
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
				{"--model", "gemini-4-neon"},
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

func agyExecArgsForTest(p *AgyCLIProvider, req ChatRequest, prompt, resumeThread string) []string {
	args, _ := p.buildExecArgsWithStdin(req, prompt, resumeThread, "")
	return args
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
	args := agyExecArgsForTest(p, req, "hi", "")
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(argAfter(args, "--settings")), &settings); err != nil {
		t.Fatalf("settings not JSON: %v (%v)", err, args)
	}
	want := []string{
		"read_file(" + wd + ")", "read_file(" + wd + "/**)",
		"read_file(" + extra + ")", "read_file(" + extra + "/**)",
		"command(ls)", "command(rg)", "command(grep)",
		"command(git grep)", "command(git --no-pager grep)",
		"command(git ls-files)", "command(git --no-pager ls-files)",
	}
	if strings.Join(settings.Permissions.Allow, "|") != strings.Join(want, "|") {
		t.Fatalf("allow = %v, want %v", settings.Permissions.Allow, want)
	}
	if len(settings.Permissions.Deny) == 0 {
		t.Fatal("deny rules missing in read-only mode")
	}
	for _, rule := range append(append([]string{}, settings.Permissions.Allow...), settings.Permissions.Deny...) {
		if !(strings.HasPrefix(rule, "read_file(") || strings.HasPrefix(rule, "command(")) || !strings.HasSuffix(rule, ")") {
			t.Fatalf("malformed rule %q granted in read-only mode", rule)
		}
	}
	for _, rule := range settings.Permissions.Deny {
		if rule == "write_file(*)" {
			t.Fatalf("deny must not contain %q", rule)
		}
	}
	if got := agyReadOnlyAllowRules("", nil); got != nil {
		t.Fatalf("agyReadOnlyAllowRules empty = %v, want nil", got)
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
	args := agyExecArgsForTest(p, ChatRequest{}, "hi", "")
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
			args := agyExecArgsForTest(p, ChatRequest{}, "hi", "")
			if !containsSubsequence(args, []string{"--mode", "plan"}) {
				t.Fatalf("missing --mode plan: %v", args)
			}
			if containsArgs(args, "--disable-slash-commands") {
				t.Fatalf("--disable-slash-commands must be off when a mode is set: %v", args)
			}
			settings := argAfter(args, "--settings")
			if !strings.Contains(settings, "read_file(") || !strings.Contains(settings, "command(git grep)") || !strings.Contains(settings, "\"deny\":") {
				t.Fatalf("settings = %q", settings)
			}
			if strings.Contains(settings, "write_file") || strings.Contains(settings, "command(*)") {
				t.Fatalf("settings = %q", settings)
			}
		})
	}
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy", Mode: "accept-edits"}, config.SandboxConfig{}, config.ApprovalConfig{})
	if containsArgs(agyExecArgsForTest(p, ChatRequest{}, "hi", ""), "--settings") {
		t.Fatal("accept-edits must not get a read grant")
	}
}

func evalAgyCommandPermission(t *testing.T, allowRules, denyRules []string, rawCmd string) bool {
	t.Helper()
	for _, rule := range append(append([]string{}, allowRules...), denyRules...) {
		if !strings.HasPrefix(rule, "command(regex:") {
			continue
		}
		pattern := strings.TrimSuffix(strings.TrimPrefix(rule, "command(regex:"), ")")
		if _, err := regexp.Compile(pattern); err != nil {
			t.Fatalf("regex rule %q does not compile: %v", rule, err)
		}
		regexp.MustCompile(pattern)
	}
	exact := strings.ContainsAny(rawCmd, "><`$")
	cmdTokens := strings.Fields(rawCmd)
	normalized := cmdTokens
	if len(cmdTokens) > 0 && cmdTokens[0] == "git" {
		idx := 1
		for idx < len(cmdTokens) && strings.HasPrefix(cmdTokens[idx], "-") {
			flag := cmdTokens[idx]
			idx++
			if (flag == "-c" || flag == "-C") && idx < len(cmdTokens) {
				idx++
			}
		}
		normalized = append([]string{"git"}, cmdTokens[idx:]...)
	}
	prefixMatch := func(targetTokens, tokens []string) bool {
		if len(targetTokens) == 0 || len(targetTokens) > len(tokens) {
			return false
		}
		for i, tok := range targetTokens {
			if tok != tokens[i] {
				return false
			}
		}
		return true
	}
	matches := func(rule string) bool {
		if !strings.HasPrefix(rule, "command(") || !strings.HasSuffix(rule, ")") {
			return false
		}
		target := strings.TrimSuffix(strings.TrimPrefix(rule, "command("), ")")
		if strings.HasPrefix(target, "regex:") {
			pattern := strings.TrimPrefix(target, "regex:")
			if exact {
				return regexp.MustCompile("^(?:" + pattern + ")$").MatchString(rawCmd)
			}
			patternTokens := strings.Fields(pattern)
			if len(patternTokens) > len(cmdTokens) {
				return false
			}
			for i, pt := range patternTokens {
				if !regexp.MustCompile("^(?:" + pt + ")$").MatchString(cmdTokens[i]) {
					return false
				}
			}
			return true
		}
		if exact {
			return rawCmd == target
		}
		targetTokens := strings.Fields(target)
		return prefixMatch(targetTokens, cmdTokens) || prefixMatch(targetTokens, normalized)
	}
	for _, rule := range denyRules {
		if matches(rule) {
			return false
		}
	}
	for _, rule := range allowRules {
		if matches(rule) {
			return true
		}
	}
	return false
}

func TestAgyCLIProvider_ReviewSnapshotIsolatesWorkspaceAndVerifies(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{Mode: "yolo"})
	sourceRoot := t.TempDir()
	extraRoot := t.TempDir()
	snapshot, err := NewReviewSnapshot(ReviewSnapshotHead, sourceRoot, sourceRoot, "1111111111111111111111111111111111111111", nil)
	if err != nil {
		t.Fatal(err)
	}
	isolatedRoot := t.TempDir()
	runCodexProviderGit(t, isolatedRoot, "init")
	isolatedDir := filepath.Join(isolatedRoot, "pkg", "nested")
	if err := os.MkdirAll(isolatedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var got AgyCLICommand
	cleaned := false
	verified := false
	var verifiedDir string
	p.reviewWorkspace = func(_ context.Context, gotSnapshot *ReviewSnapshot) (string, func(), error) {
		if gotSnapshot != snapshot {
			t.Fatalf("snapshot pointer changed before provider: got %p want %p", gotSnapshot, snapshot)
		}
		return isolatedDir, func() { cleaned = true }, nil
	}
	p.reviewVerifier = func(_ context.Context, workDir string, gotSnapshot *ReviewSnapshot) error {
		if gotSnapshot != snapshot {
			t.Fatalf("verifier snapshot changed: got %p want %p", gotSnapshot, snapshot)
		}
		verified = true
		verifiedDir = workDir
		return nil
	}
	p.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		got = cmd
		line := `{"event":"result","result":{"status":"SUCCESS","response":"review ok"}}`
		return AgyCLICommandResult{Stdout: []byte(line)}, nil
	}
	req := ChatRequest{
		Model:          "agy/gemini-4-neon-high",
		Messages:       []Message{{Role: "user", Content: "## Repository Information\n\n- **Root**: " + sourceRoot + "\n\nreview this change"}},
		Metadata:       map[string]string{RequestMetadataReadOnly: "true", RequestMetadataReadRoots: extraRoot},
		ReviewSnapshot: snapshot,
	}
	resp, err := p.ChatCompletion(context.Background(), req)
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "review ok" {
		t.Fatalf("response = %+v", resp)
	}
	if got.Dir != isolatedRoot {
		t.Fatalf("cmd.Dir = %q, want isolated snapshot root %q", got.Dir, isolatedRoot)
	}
	if !containsSubsequence(got.Args, []string{"--mode", "plan"}) {
		t.Fatalf("missing --mode plan: %v", got.Args)
	}
	settings := argAfter(got.Args, "--settings")
	if settings == "" {
		t.Fatalf("missing --settings: %v", got.Args)
	}
	if !strings.Contains(settings, "read_file("+isolatedRoot+")") || !strings.Contains(settings, "read_file("+isolatedRoot+"/**)") {
		t.Fatalf("settings = %q, want isolated root grant", settings)
	}
	if strings.Contains(settings, sourceRoot) || strings.Contains(settings, extraRoot) {
		t.Fatalf("settings = %q leaks live host root", settings)
	}
	promptArg := argAfter(got.Args, "--print")
	for _, want := range []string{"Authoritative review repository root: " + isolatedRoot, "Authoritative review working directory: " + isolatedDir, "- **Root**: " + isolatedRoot + " (isolated immutable snapshot)"} {
		if !strings.Contains(promptArg, want) {
			t.Fatalf("prompt missing %q:\n%s", want, promptArg)
		}
	}
	if strings.Contains(promptArg, "- **Root**: "+sourceRoot) {
		t.Fatalf("prompt exposed live checkout root:\n%s", promptArg)
	}
	if !verified || verifiedDir != isolatedRoot {
		t.Fatalf("reviewVerifier called=%v dir=%q, want %q", verified, verifiedDir, isolatedRoot)
	}
	if !cleaned {
		t.Fatal("disposable review workspace was not cleaned")
	}
	p.reviewVerifier = func(_ context.Context, workDir string, gotSnapshot *ReviewSnapshot) error {
		return errors.New("tracked source changed")
	}
	if _, err := p.ChatCompletion(context.Background(), req); err == nil || !strings.Contains(err.Error(), "agy review changed the captured source snapshot") || !strings.Contains(err.Error(), "tracked source changed") {
		t.Fatalf("verifier error: err = %v, want wrapped agy verifier failure", err)
	}
}

func TestAgyCLIProvider_LargePromptUsesStreamJSONStdin(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{})
	var got AgyCLICommand
	p.runner = func(_ context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
		got = cmd
		line := `{"event":"result","result":{"status":"SUCCESS","response":"ok"}}`
		return AgyCLICommandResult{Stdout: []byte(line)}, nil
	}
	large := strings.Repeat("x", 32*1024)
	if _, err := p.ChatCompletion(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: large}}}); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if containsArgs(got.Args, "--print") {
		t.Fatalf("large prompt still passed via --print: %v", got.Args)
	}
	if !containsSubsequence(got.Args, []string{"--input-format", "stream-json", "--output-format", "stream-json"}) {
		t.Fatalf("missing stream-json input args: %v", got.Args)
	}
	if !strings.HasSuffix(got.Stdin, "\n") {
		t.Fatal("stdin missing trailing newline")
	}
	var event struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(got.Stdin)), &event); err != nil {
		t.Fatalf("stdin not NDJSON: %v", err)
	}
	if event.Event != "user" {
		t.Fatalf("event = %q, want user", event.Event)
	}
	if len(event.Message.Content) < 32*1024 || !strings.Contains(event.Message.Content, large) {
		t.Fatalf("stdin content does not carry large prompt (len=%d)", len(event.Message.Content))
	}
	exact := strings.Repeat("a", 32*1024)
	args, stdin := p.buildExecArgsWithStdin(ChatRequest{}, exact, "", "")
	if containsArgs(args, "--print") {
		t.Fatalf("exact 32KiB prompt used --print: %v", args)
	}
	var exactEvent struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdin)), &exactEvent); err != nil {
		t.Fatalf("exact threshold stdin not NDJSON: %v", err)
	}
	if exactEvent.Message.Content != exact {
		t.Fatalf("exact threshold stdin content mismatch len=%d", len(exactEvent.Message.Content))
	}
}

func TestAgyModelsFromConfig_IncludesBuckbotModels(t *testing.T) {
	models := config.ModelConfig{DefaultProvider: "agy", Planning: "agy/planning-model"}
	got := agyModelsFromConfig(models, "agy/buckbot-model", "agy/buckbot-critic:high", "codex/not-agy", "buckbot-plain")
	for _, want := range []string{"agy/buckbot-model", "agy/buckbot-critic", "agy/buckbot-plain"} {
		found := false
		for _, modelID := range got {
			if modelID == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("agyModelsFromConfig = %v, missing %q", got, want)
		}
	}
	for _, modelID := range got {
		if modelID == "codex/not-agy" || strings.HasSuffix(modelID, ":high") {
			t.Fatalf("agyModelsFromConfig = %v leaked %q", got, modelID)
		}
	}
}

func TestAgyReadOnlyPermissions_CommandEvaluation(t *testing.T) {
	allowRules := agyReadOnlyAllowRules(t.TempDir(), nil)
	denyRules := agyReadOnlyDenyRules()
	tests := []struct {
		name    string
		rawCmd  string
		allowed bool
	}{
		{"ls", "ls", true},
		{"ls_args", "ls -la internal/query", true},
		{"rg", "rg growTo internal/query", true},
		{"rg_files", "rg --files internal/query", true},
		{"rg_flags", "rg -n -i --dfa-size-limit=10M growTo internal/query", true},
		{"grep", "grep -rn growTo internal/query", true},
		{"git_grep", "git grep growTo internal/query", true},
		{"git_no_pager_grep", "git --no-pager grep -n growTo internal/query", true},
		{"git_ls_files", "git ls-files internal/query", true},
		{"git_no_pager_ls_files", "git --no-pager ls-files", true},
		{"rg_pre", "rg --pre sh growTo", false},
		{"rg_pre_equals", "rg --pre=sh growTo", false},
		{"rg_pre_after_flags", "rg -n -i -C 2 --pre=sh growTo internal/query", false},
		{"rg_pre_glob", "rg --pre-glob *.go growTo", false},
		{"rg_z", "rg -z growTo a.gz", false},
		{"rg_nz", "rg -nz growTo a.gz", false},
		{"rg_search_zip", "rg --search-zip growTo a.gz", false},
		{"rg_too_many_args_pre", "rg -a -b -c -d -e -f -g -h -i -j -k -l --pre=sh x", false},
		{"git_status", "git status", false},
		{"git_diff", "git diff", false},
		{"git_checkout", "git checkout .", false},
		{"git_clean", "git clean -fd", false},
		{"git_alias", "git my-alias", false},
		{"git_c_config", "git -c core.pager=sh grep growTo", false},
		{"git_config_env", "git --config-env=core.pager=X grep growTo", false},
		{"git_exec_path", "git --exec-path=/tmp grep growTo", false},
		{"git_p_flag", "git -p grep growTo", false},
		{"git_paginate", "git --paginate grep growTo", false},
		{"git_C_flag", "git -C /etc grep root", false},
		{"git_grep_Osh", "git grep -Osh growTo", false},
		{"git_grep_O", "git grep -n -O sh growTo", false},
		{"git_open_files_in_pager", "git --no-pager grep -n -i --open-files-in-pager=sh growTo", false},
		{"git_grep_textconv", "git grep --textconv growTo", false},
		{"git_too_many_args_Osh", "git grep -a -b -c -d -e -f -g -h -i -j -k -l -m -Osh x", false},
		{"find_delete", "find . -delete", false},
		{"find_exec", "find . -exec sh -c id ;", false},
		{"ls_redirect", "ls internal/query > out.txt", false},
		{"rg_append_redirect", "rg growTo >> out.txt", false},
		{"rg_dollar_subshell", "rg $(id) growTo", false},
		{"rg_backtick", "rg `id` growTo", false},
		{"rm_rf", "rm -rf .", false},
		{"sh_c", "sh -c id", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := evalAgyCommandPermission(t, allowRules, denyRules, tc.rawCmd); got != tc.allowed {
				t.Fatalf("evalAgyCommandPermission(%q) = %v, want %v", tc.rawCmd, got, tc.allowed)
			}
		})
	}
}

func TestAgyModelInfoHasExplicitZeroPricing(t *testing.T) {
	info := newAgyModelInfo("agy/gemini-helium-high", "Gemini Helium (High)")
	if !info.PricingKnown {
		t.Fatalf("newAgyModelInfo(%q).PricingKnown = false, want true", info.ID)
	}
	if info.Pricing.Prompt != 0 || info.Pricing.Completion != 0 {
		t.Fatalf("newAgyModelInfo(%q).Pricing = %+v, want zero pricing", info.ID, info.Pricing)
	}
	catalog := agyFallbackCatalog(nil)
	want := []string{
		"agy/gemini-helium-high",
		"agy/gemini-helium-medium",
		"agy/gemini-helium-xhigh",
	}
	for _, id := range want {
		found := false
		for _, entry := range catalog {
			if entry.ID == id {
				found = true
				if !entry.PricingKnown {
					t.Fatalf("agyFallbackCatalog entry %q PricingKnown = false, want true", id)
				}
				break
			}
		}
		if !found {
			t.Fatalf("agyFallbackCatalog missing %q", id)
		}
	}
}

func TestAgyEffortArgsOmitsFlagWhenModelEmbedsEffort(t *testing.T) {
	p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{Mode: "safe"})
	for _, tc := range []struct {
		name      string
		model     string
		effort    string
		wantFlags []string
		noEffort  bool
	}{
		{name: "helium_high_skips_low", model: "agy/gemini-helium-high", effort: "low", noEffort: true},
		{name: "neon_xhigh_skips_medium", model: "agy/gemini-4-neon-xhigh", effort: "medium", noEffort: true},
		{name: "default_emits_low", model: "agy/default", effort: "low", wantFlags: []string{"--effort", "low"}},
		{name: "custom_emits_high", model: "agy/custom-model", effort: "high", wantFlags: []string{"--effort", "high"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := ChatRequest{
				Model:     tc.model,
				Reasoning: &ReasoningConfig{Effort: tc.effort},
			}
			args := agyExecArgsForTest(p, req, "hi", "")
			if tc.noEffort {
				if containsArgs(args, "--effort") {
					t.Fatalf("args %v unexpectedly included --effort for model %q", args, tc.model)
				}
				return
			}
			if !containsSubsequence(args, tc.wantFlags) {
				t.Fatalf("args %v missing expected flags %v", args, tc.wantFlags)
			}
		})
	}
}

func TestAgyReadOnlyPromptWarnsAndRetriesOnceOnAutoDeniedCommand(t *testing.T) {
	t.Run("retries_once_and_succeeds", func(t *testing.T) {
		p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{Mode: "safe"})
		var prompts []string
		p.runner = func(ctx context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
			prompt := argAfter(cmd.Args, "--print")
			if prompt == "" {
				prompt = cmd.Stdin
			}
			prompts = append(prompts, prompt)
			if len(prompts) == 1 {
				return AgyCLICommandResult{
					Stdout: []byte(`{"event":"result","result":{"status":"SUCCESS","response":"","denied_actions":[{"action":"command"}]}}` + "\n"),
					Stderr: []byte("agy: no output produced — a tool required the \"command\" permission that headless mode cannot prompt for, so it was auto-denied.\n"),
				}, nil
			}
			return AgyCLICommandResult{
				Stdout: []byte(`{"event":"result","result":{"status":"SUCCESS","response":"REVIEW_OK"}}` + "\n"),
			}, nil
		}
		resp, err := p.ChatCompletion(context.Background(), ChatRequest{
			Model:    "agy/gemini-helium-high",
			Messages: []Message{{Role: "user", Content: "Review this diff."}},
			Metadata: map[string]string{RequestMetadataReadOnly: "true"},
		})
		if err != nil {
			t.Fatalf("ChatCompletion error = %v, want nil after retry", err)
		}
		if len(prompts) != 2 {
			t.Fatalf("attempts = %d, want 2", len(prompts))
		}
		if !strings.Contains(prompts[0], "git diff") || !strings.Contains(prompts[0], "read_file") {
			t.Fatalf("first read-only prompt missing headless constraint: %q", prompts[0])
		}
		if !strings.Contains(strings.ToLower(prompts[1]), "without calling any shell command") {
			t.Fatalf("retry prompt missing no-shell-command instruction: %q", prompts[1])
		}
		if got := resp.Choices[0].Message.Content; got != "REVIEW_OK" {
			t.Fatalf("content = %q, want REVIEW_OK", got)
		}
	})

	t.Run("stops_after_single_retry_when_denied_twice", func(t *testing.T) {
		p := NewAgyCLIProvider(config.AgyConfig{Command: "agy"}, config.SandboxConfig{}, config.ApprovalConfig{Mode: "safe"})
		attempts := 0
		p.runner = func(ctx context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
			attempts++
			return AgyCLICommandResult{
				Stdout: []byte(`{"event":"result","result":{"status":"SUCCESS","response":"","denied_actions":[{"action":"command"}]}}` + "\n"),
				Stderr: []byte("agy: no output produced — a tool required the \"command\" permission that headless mode cannot prompt for, so it was auto-denied.\n"),
			}, nil
		}
		_, err := p.ChatCompletion(context.Background(), ChatRequest{
			Model:    "agy/gemini-helium-high",
			Messages: []Message{{Role: "user", Content: "Review this diff."}},
			Metadata: map[string]string{RequestMetadataReadOnly: "true"},
		})
		if err == nil || !strings.Contains(err.Error(), "auto-denied") {
			t.Fatalf("err = %v, want auto-denied error", err)
		}
		if attempts != 2 {
			t.Fatalf("attempts = %d, want 2 (no infinite loop)", attempts)
		}
	})
}
