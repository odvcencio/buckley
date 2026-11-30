package oneshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tools"
)

func TestCLIInvokerCodex_UsesSingleCompleteOutputSchemaFile(t *testing.T) {
	tool := testCLITool()
	tempDir := t.TempDir()
	var got CLICommand
	var schemaPath string
	wantSchema, err := marshalCLISchema(tool.Parameters)
	if err != nil {
		t.Fatalf("marshal expected schema: %v", err)
	}

	inv, err := NewCLIInvoker(CLIInvokerConfig{
		Backend:         CLIBackendCodex,
		Model:           "gpt-5.4-mini",
		ReasoningEffort: "xhigh",
		TempDir:         tempDir,
		Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
			got = cmd
			schemaPaths := codexOutputSchemaPaths(cmd.Args)
			if len(schemaPaths) != 1 {
				t.Fatalf("output schema paths = %v, want exactly one", schemaPaths)
			}
			schemaPath = schemaPaths[0]
			schemaData, err := os.ReadFile(schemaPath)
			if err != nil {
				t.Fatalf("read schema: %v", err)
			}
			if !bytes.Equal(schemaData, wantSchema) {
				t.Fatalf("schema file differs from complete marshaled schema\ngot:\n%s\nwant:\n%s", schemaData, wantSchema)
			}

			var schema map[string]any
			if err := json.Unmarshal(schemaData, &schema); err != nil {
				t.Fatalf("unmarshal schema: %v", err)
			}
			if schema["type"] != "object" || schema["additionalProperties"] != false {
				t.Fatalf("schema should be a closed object: %s", schemaData)
			}
			properties, ok := schema["properties"].(map[string]any)
			if !ok || len(properties) != len(tool.Parameters.Properties) {
				t.Fatalf("schema properties = %#v, want all %d properties", schema["properties"], len(tool.Parameters.Properties))
			}
			for name := range tool.Parameters.Properties {
				if _, ok := properties[name]; !ok {
					t.Fatalf("schema missing property %q: %s", name, schemaData)
				}
				if !schemaRequiredContains(schema, name) {
					t.Fatalf("schema missing required property %q: %s", name, schemaData)
				}
			}
			return CLICommandResult{Stdout: []byte(`{"action":"add","subject":"CLI backend","body":["Adds Codex CLI output-schema support"]}`)}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCLIInvoker: %v", err)
	}

	result, trace, err := inv.Invoke(context.Background(), "system", "user", tool, nil)
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if result.ToolCall == nil || result.ToolCall.Name != "generate_commit" {
		t.Fatalf("unexpected tool call: %+v", result.ToolCall)
	}
	if trace == nil || trace.Provider != "codex-cli" {
		t.Fatalf("unexpected trace: %+v", trace)
	}
	if got.Name != "codex" {
		t.Fatalf("command name = %q, want codex", got.Name)
	}
	if !containsSubsequence(got.Args, []string{"exec", "--output-schema"}) {
		t.Fatalf("unexpected codex args: %v", got.Args)
	}
	if !containsSubsequence(got.Args, []string{"--model", "gpt-5.4-mini"}) {
		t.Fatalf("codex args missing model: %v", got.Args)
	}
	if !containsSubsequence(got.Args, []string{"-c", `model_reasoning_effort="xhigh"`}) {
		t.Fatalf("codex args missing reasoning effort: %v", got.Args)
	}
	if got.Args[len(got.Args)-1] != "-" {
		t.Fatalf("codex prompt should be read from stdin, args: %v", got.Args)
	}
	for _, want := range []string{"system", "user", "Return only a JSON object", "`generate_commit`"} {
		if !strings.Contains(got.Stdin, want) {
			t.Fatalf("stdin missing %q: %q", want, got.Stdin)
		}
	}
	for _, forbidden := range []string{"JSON schema:", `"properties"`, `"action"`, `"subject"`, `"body"`} {
		if strings.Contains(got.Stdin, forbidden) {
			t.Fatalf("stdin duplicated schema fragment %q: %q", forbidden, got.Stdin)
		}
	}
	if _, err := os.Stat(schemaPath); !os.IsNotExist(err) {
		t.Fatalf("schema file should be cleaned up, stat err: %v", err)
	}
}

func TestCLIInvokerCodex_RejectsReservedOutputSchemaExtraArgsBeforeEffects(t *testing.T) {
	tests := []struct {
		name      string
		extraArgs []string
	}{
		{name: "separate", extraArgs: []string{"--output-schema", "attacker-schema.json"}},
		{name: "equals", extraArgs: []string{"--output-schema=attacker-schema.json"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			runnerCalls := 0
			inv, err := NewCLIInvoker(CLIInvokerConfig{
				Backend:   CLIBackendCodex,
				ExtraArgs: tt.extraArgs,
				TempDir:   tempDir,
				Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
					runnerCalls++
					return CLICommandResult{Stdout: []byte(`{"action":"add"}`)}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewCLIInvoker: %v", err)
			}

			result, trace, err := inv.Invoke(context.Background(), "system", "user evidence", testCLITool(), nil)
			if err == nil || !strings.Contains(err.Error(), "conflicts with reserved --output-schema") {
				t.Fatalf("Invoke error = %v, want reserved output schema rejection", err)
			}
			if result != nil {
				t.Fatalf("result = %+v, want nil", result)
			}
			if trace == nil || trace.Error == "" || len(trace.ToolCalls) != 0 {
				t.Fatalf("failure trace should record the rejection without a tool call: %+v", trace)
			}
			if runnerCalls != 0 {
				t.Fatalf("runner calls = %d, want zero", runnerCalls)
			}
			entries, err := os.ReadDir(tempDir)
			if err != nil {
				t.Fatalf("read temp dir: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("temp artifacts = %v, want none", entries)
			}
		})
	}
}

func TestCodexOutputSchemaPaths_CountsSeparateAndEqualsForms(t *testing.T) {
	paths := codexOutputSchemaPaths([]string{
		"exec",
		"--output-schema", "first.json",
		"--output-schema=second.json",
	})
	if len(paths) != 2 || paths[0] != "first.json" || paths[1] != "second.json" {
		t.Fatalf("paths = %v, want both output schema spellings", paths)
	}
}

func TestCLIInvokerCodex_LargeSchemaDoesNotGrowStdin(t *testing.T) {
	const propertyCount = 512
	const toolName = "schema_size_invariant"

	smallTool := tools.Definition{
		Name: toolName,
		Parameters: tools.ObjectSchema(map[string]tools.Property{
			"field_0000": tools.StringProperty("small field"),
		}, "field_0000"),
	}
	largeProperties := make(map[string]tools.Property, propertyCount)
	largeRequired := make([]string, 0, propertyCount)
	largeOutput := make(map[string]string, propertyCount)
	for i := 0; i < propertyCount; i++ {
		name := fmt.Sprintf("field_%04d", i)
		largeProperties[name] = tools.StringProperty(strings.Repeat("large schema description ", 4))
		largeRequired = append(largeRequired, name)
		largeOutput[name] = "value"
	}
	largeTool := tools.Definition{
		Name:       toolName,
		Parameters: tools.ObjectSchema(largeProperties, largeRequired...),
	}
	largeStdout, err := json.Marshal(largeOutput)
	if err != nil {
		t.Fatalf("marshal large output: %v", err)
	}

	type measurement struct {
		stdin       string
		schemaBytes int
	}
	invoke := func(tool tools.Definition, stdout []byte) measurement {
		t.Helper()
		var got measurement
		inv, err := NewCLIInvoker(CLIInvokerConfig{
			Backend: CLIBackendCodex,
			TempDir: t.TempDir(),
			Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
				paths := codexOutputSchemaPaths(cmd.Args)
				if len(paths) != 1 {
					t.Fatalf("output schema paths = %v, want exactly one", paths)
				}
				schemaData, err := os.ReadFile(paths[0])
				if err != nil {
					t.Fatalf("read schema: %v", err)
				}
				got = measurement{stdin: cmd.Stdin, schemaBytes: len(schemaData)}
				return CLICommandResult{Stdout: stdout}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewCLIInvoker: %v", err)
		}
		result, _, err := inv.Invoke(context.Background(), "fixed system", "fixed user evidence", tool, nil)
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		if result == nil || result.ToolCall == nil {
			t.Fatalf("missing tool call: %+v", result)
		}
		return got
	}

	small := invoke(smallTool, []byte(`{"field_0000":"value"}`))
	large := invoke(largeTool, largeStdout)
	if small.stdin != large.stdin {
		t.Fatalf("Codex stdin changed with schema size: small=%d bytes large=%d bytes", len(small.stdin), len(large.stdin))
	}
	if large.schemaBytes <= small.schemaBytes {
		t.Fatalf("large schema file = %d bytes, want greater than small schema file %d", large.schemaBytes, small.schemaBytes)
	}
	t.Logf("Codex stdin=%d bytes; schema file grew from %d to %d bytes", len(small.stdin), small.schemaBytes, large.schemaBytes)
}

func TestCLIInvokerCodex_ValidOutputRoundTrips(t *testing.T) {
	inv, err := NewCLIInvoker(CLIInvokerConfig{
		Backend: CLIBackendCodex,
		TempDir: t.TempDir(),
		Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
			return CLICommandResult{Stdout: []byte(`{"action":"add","subject":"Round trip","body":["Preserved"]}`)}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCLIInvoker: %v", err)
	}

	result, _, err := inv.Invoke(context.Background(), "system", "user evidence", testCLITool(), nil)
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	var payload struct {
		Action  string   `json:"action"`
		Subject string   `json:"subject"`
		Body    []string `json:"body"`
	}
	if result == nil || result.ToolCall == nil {
		t.Fatalf("missing tool call: %+v", result)
	}
	if err := result.ToolCall.Unmarshal(&payload); err != nil {
		t.Fatalf("unmarshal tool call: %v", err)
	}
	if payload.Action != "add" || payload.Subject != "Round trip" || len(payload.Body) != 1 || payload.Body[0] != "Preserved" {
		t.Fatalf("round-trip payload = %+v", payload)
	}
}

func TestCLIInvokerCodex_MalformedOutputFailsClosed(t *testing.T) {
	inv, err := NewCLIInvoker(CLIInvokerConfig{
		Backend: CLIBackendCodex,
		TempDir: t.TempDir(),
		Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
			return CLICommandResult{Stdout: []byte(`{"action":`)}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCLIInvoker: %v", err)
	}

	result, trace, err := inv.Invoke(context.Background(), "system", "user evidence", testCLITool(), nil)
	if err == nil {
		t.Fatal("expected malformed output error")
	}
	if result != nil {
		t.Fatalf("result = %+v, want nil", result)
	}
	if trace == nil || trace.Error == "" || len(trace.ToolCalls) != 0 {
		t.Fatalf("failure trace should record the error without a tool call: %+v", trace)
	}
	if !strings.Contains(err.Error(), "parse codex CLI JSON output") {
		t.Fatalf("error = %q, want parse failure", err)
	}
}

func TestCLIInvokerClaudeUnwrapsJSONResult(t *testing.T) {
	tool := tools.Definition{
		Name:        "generate_pull_request",
		Description: "Generate PR",
		Parameters: tools.ObjectSchema(map[string]tools.Property{
			"title":   tools.StringProperty("title"),
			"summary": tools.StringProperty("summary"),
			"changes": tools.ArrayProperty("changes", tools.StringProperty("change")),
			"testing": tools.ArrayProperty("testing", tools.StringProperty("test")),
		}, "title", "summary", "changes", "testing"),
	}

	inv, err := NewCLIInvoker(CLIInvokerConfig{
		Backend: CLIBackendClaude,
		Model:   "sonnet",
		Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
			if cmd.Name != "claude" {
				t.Fatalf("command name = %q, want claude", cmd.Name)
			}
			if !containsSubsequence(cmd.Args, []string{"--print", "--input-format", "text", "--output-format", "json"}) {
				t.Fatalf("unexpected claude args: %v", cmd.Args)
			}
			if !containsSubsequence(cmd.Args, []string{"--model", "sonnet"}) {
				t.Fatalf("claude args missing model: %v", cmd.Args)
			}
			if !strings.Contains(strings.Join(cmd.Args, " "), "--json-schema") {
				t.Fatalf("claude args missing schema: %v", cmd.Args)
			}
			wrapped := map[string]string{
				"type":   "result",
				"result": `{"title":"Add CLI backends","summary":"Adds CLI-backed one-shot generation.","changes":["Adds Claude support"],"testing":["go test ./pkg/oneshot"]}`,
			}
			data, _ := json.Marshal(wrapped)
			return CLICommandResult{Stdout: data}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCLIInvoker: %v", err)
	}

	result, _, err := inv.Invoke(context.Background(), "system", "user", tool, nil)
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	var payload struct {
		Title string `json:"title"`
	}
	if err := result.ToolCall.Unmarshal(&payload); err != nil {
		t.Fatalf("unmarshal tool call: %v", err)
	}
	if payload.Title != "Add CLI backends" {
		t.Fatalf("title = %q", payload.Title)
	}
}

func TestNewCLIInvokerRejectsUnsupportedBackend(t *testing.T) {
	_, err := NewCLIInvoker(CLIInvokerConfig{Backend: "api"})
	if err == nil {
		t.Fatal("expected unsupported backend error")
	}
}

func TestParseCLIJSONExtractsPreambleObject(t *testing.T) {
	raw, err := parseCLIJSON([]byte("thinking...\n```json\n{\"action\":\"add\"}\n```"))
	if err != nil {
		t.Fatalf("parseCLIJSON: %v", err)
	}
	if string(raw) != `{"action":"add"}` {
		t.Fatalf("raw = %s", raw)
	}
}

func TestMarshalCLISchemaClosesObjects(t *testing.T) {
	data, err := marshalCLISchema(testCLITool().Parameters)
	if err != nil {
		t.Fatalf("marshalCLISchema: %v", err)
	}
	if !strings.Contains(string(data), `"additionalProperties": false`) {
		t.Fatalf("schema should include additionalProperties false: %s", data)
	}
}

func TestMarshalCLISchemaRequiresNullableOptionalProperties(t *testing.T) {
	tool := tools.Definition{
		Name:        "generate_commit",
		Description: "Generate commit",
		Parameters: tools.ObjectSchema(map[string]tools.Property{
			"action": tools.StringProperty("action"),
			"scope":  tools.StringProperty("scope"),
		}, "action"),
	}

	data, err := marshalCLISchema(tool.Parameters)
	if err != nil {
		t.Fatalf("marshalCLISchema: %v", err)
	}

	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	if !schemaRequiredContains(schema, "action") || !schemaRequiredContains(schema, "scope") {
		t.Fatalf("required should include all properties: %s", data)
	}

	props := schema["properties"].(map[string]any)
	scope := props["scope"].(map[string]any)
	if !schemaTypeIncludes(scope["type"], "null") {
		t.Fatalf("optional property should allow null: %s", data)
	}

	action := props["action"].(map[string]any)
	if schemaTypeIncludes(action["type"], "null") {
		t.Fatalf("required property should not allow null: %s", data)
	}
}

func TestCLIInvokerMarksEstimatedUsageAndUnknownCost(t *testing.T) {
	for _, backend := range []string{CLIBackendCodex, CLIBackendClaude, CLIBackendAntigravity} {
		t.Run(backend, func(t *testing.T) {
			inv, err := NewCLIInvoker(CLIInvokerConfig{
				Backend: backend,
				TempDir: t.TempDir(),
				Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
					return CLICommandResult{Stdout: []byte(`{"action":"add","subject":"CLI provenance"}`)}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewCLIInvoker: %v", err)
			}

			_, trace, err := inv.Invoke(context.Background(), "system", "user evidence", testCLITool(), nil)
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			if !trace.Tokens.Estimated {
				t.Fatalf("trace tokens = %+v, want estimated local counts", trace.Tokens)
			}
			if !trace.CostUnknown || trace.Cost != 0 {
				t.Fatalf("trace cost = %v unknown=%v, want unknown zero cost because CLI backends report no pricing", trace.Cost, trace.CostUnknown)
			}
		})
	}
}

func testCLITool() tools.Definition {
	return tools.Definition{
		Name:        "generate_commit",
		Description: "Generate commit",
		Parameters: tools.ObjectSchema(map[string]tools.Property{
			"action":  tools.StringProperty("action"),
			"subject": tools.StringProperty("subject"),
			"body":    tools.ArrayProperty("body", tools.StringProperty("bullet")),
		}, "action", "subject", "body"),
	}
}

func containsSubsequence(values, want []string) bool {
	if len(want) == 0 {
		return true
	}
	next := 0
	for _, value := range values {
		if value == want[next] {
			next++
			if next == len(want) {
				return true
			}
		}
	}
	return false
}

func codexOutputSchemaPaths(args []string) []string {
	var paths []string
	for i, arg := range args {
		if strings.HasPrefix(arg, "--output-schema=") {
			paths = append(paths, strings.TrimPrefix(arg, "--output-schema="))
			continue
		}
		if arg != "--output-schema" {
			continue
		}
		if i+1 >= len(args) {
			paths = append(paths, "")
			continue
		}
		paths = append(paths, args[i+1])
	}
	return paths
}

func schemaRequiredContains(schema map[string]any, want string) bool {
	required, ok := schema["required"].([]any)
	if !ok {
		return false
	}
	for _, value := range required {
		if value == want {
			return true
		}
	}
	return false
}

func schemaTypeIncludes(value any, want string) bool {
	switch typ := value.(type) {
	case string:
		return typ == want
	case []any:
		for _, item := range typ {
			if item == want {
				return true
			}
		}
	}
	return false
}
func TestParseCLIJSONClaudeEventArrayPrefersStructuredOutput(t *testing.T) {
	stdout := []byte(`[{"type":"system","message":{"ignore":true}},{"type":"result","result":"{\"title\":\"fallback\"}","structured_output":{"title":"preferred"}}]`)
	raw, err := parseCLIJSON(stdout)
	if err != nil {
		t.Fatalf("parseCLIJSON: %v", err)
	}
	var payload struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Title != "preferred" {
		t.Fatalf("title = %q, want preferred structured output", payload.Title)
	}
}

func TestParseCLIJSONClaudeEventArrayFallsBackToResult(t *testing.T) {
	stdout := []byte(`[{"type":"system"},{"type":"result","result":"{\"action\":\"commit\"}"}]`)
	raw, err := parseCLIJSON(stdout)
	if err != nil {
		t.Fatalf("parseCLIJSON: %v", err)
	}
	var payload struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Action != "commit" {
		t.Fatalf("action = %q, want commit", payload.Action)
	}
}

func TestParseCLIJSONClaudeEventArrayRejectsEnvelopeObjects(t *testing.T) {
	_, err := parseCLIJSON([]byte(`[{"type":"system"},{"type":"assistant","message":{"role":"assistant"}}]`))
	if err == nil {
		t.Fatal("expected event array without a result payload to fail")
	}
	if !strings.Contains(err.Error(), "no structured result object") {
		t.Fatalf("error = %q", err)
	}
}

func TestCLIInvokerCodex_ModelAndEffortArgs(t *testing.T) {
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		for _, modelID := range []string{"", "gpt-6.1-sol"} {
			t.Run(effort+"/"+modelID, func(t *testing.T) {
				inv, err := NewCLIInvoker(CLIInvokerConfig{Backend: CLIBackendCodex, Model: modelID, ReasoningEffort: effort, TempDir: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				cmd, cleanup, err := inv.buildCodexCommand(testCLITool(), "prompt", []byte(`{"type":"object"}`))
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				if modelID != "" && !containsSubsequence(cmd.Args, []string{"--model", modelID}) {
					t.Fatalf("explicit model missing: %v", cmd.Args)
				}
				if modelID == "" {
					for _, arg := range cmd.Args {
						if arg == "-m" || arg == "--model" || strings.HasPrefix(arg, "--model=") {
							t.Fatalf("default model should be omitted: %v", cmd.Args)
						}
					}
				}
				if effort != "" && !containsSubsequence(cmd.Args, []string{"-c", fmt.Sprintf("model_reasoning_effort=%q", effort)}) {
					t.Fatalf("effort missing: %v", cmd.Args)
				}
				if effort == "" && containsSubsequence(cmd.Args, []string{"-c"}) {
					t.Fatalf("unset effort should be omitted: %v", cmd.Args)
				}
			})
		}
	}
}

func TestCLIInvokerClaude_EffortIgnoredWithDebugNote(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	inv, err := NewCLIInvoker(CLIInvokerConfig{Backend: CLIBackendClaude, ReasoningEffort: "max"})
	if err != nil {
		t.Fatal(err)
	}
	cmd, _, err := inv.buildClaudeCommand("prompt", []byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(cmd.Args, " "), "effort") || !strings.Contains(logs.String(), "ignores reasoning effort") {
		t.Fatalf("Claude effort handling: args=%v logs=%s", cmd.Args, logs.String())
	}
}

func TestCLIInvokerAntigravity_StreamJSONStructuredOutputAndSchemaFile(t *testing.T) {
	tool := testCLITool()
	wantSchema, err := marshalCLISchema(tool.Parameters)
	if err != nil {
		t.Fatalf("marshal expected schema: %v", err)
	}

	for _, backendName := range []string{CLIBackendAntigravity, CLIBackendAgy, " AGY "} {
		t.Run(backendName, func(t *testing.T) {
			tempDir := t.TempDir()
			var got CLICommand
			var schemaPath string

			inv, err := NewCLIInvoker(CLIInvokerConfig{
				Backend:         backendName,
				Model:           "gemini-4-hydrogen-medium",
				ReasoningEffort: "high",
				TempDir:         tempDir,
				Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
					got = cmd
					schemaPaths := flagValues(cmd.Args, "--json-schema")
					if len(schemaPaths) != 1 {
						t.Fatalf("json-schema paths = %v, want exactly one", schemaPaths)
					}
					schemaPath = schemaPaths[0]
					schemaData, err := os.ReadFile(schemaPath)
					if err != nil {
						t.Fatalf("read schema: %v", err)
					}
					if !bytes.Equal(schemaData, wantSchema) {
						t.Fatalf("schema file differs from complete marshaled schema\ngot:\n%s\nwant:\n%s", schemaData, wantSchema)
					}

					stream := strings.Join([]string{
						`{"event":"init","conversation_id":"conv-1","init":{"cwd":"/repo","permission_mode":"auto","model":"gemini-4-hydrogen-medium"}}`,
						`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":0,"state":"DONE","step_type":"user_input"}}`,
						`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"{\"action\":"}}`,
						`{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"{\"action\":\"fallback\",\"subject\":\"ignored\",\"body\":[]}\n","structured_output":{"action":"add","subject":"Antigravity backend","body":["Wire agy headless stream-json mode"]},"duration_seconds":2.5,"num_turns":1,"usage":{"input_tokens":10522,"output_tokens":354,"thinking_tokens":329,"cache_read_tokens":8112,"total_tokens":10876}}}`,
					}, "\n") + "\n"
					return CLICommandResult{Stdout: []byte(stream)}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewCLIInvoker: %v", err)
			}

			result, trace, err := inv.Invoke(context.Background(), "system", "user diff: a < b && c > d", tool, nil)
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			if result == nil || result.ToolCall == nil || result.ToolCall.Name != "generate_commit" {
				t.Fatalf("unexpected result: %+v", result)
			}
			if result.ToolCall.ID != "cli-antigravity" {
				t.Fatalf("tool call ID = %q, want cli-antigravity", result.ToolCall.ID)
			}
			var payload struct {
				Action  string   `json:"action"`
				Subject string   `json:"subject"`
				Body    []string `json:"body"`
			}
			if err := result.ToolCall.Unmarshal(&payload); err != nil {
				t.Fatalf("unmarshal tool call: %v", err)
			}
			if payload.Action != "add" || payload.Subject != "Antigravity backend" || len(payload.Body) != 1 {
				t.Fatalf("payload = %+v", payload)
			}

			if trace == nil || trace.Provider != "antigravity-cli" {
				t.Fatalf("unexpected trace: %+v", trace)
			}
			if trace.Tokens.Estimated {
				t.Fatalf("trace tokens should use reported usage, got estimated: %+v", trace.Tokens)
			}
			if !trace.Tokens.UsageEvidencePresent || trace.Tokens.Input != 10522 || trace.Tokens.Output != 354 || trace.Tokens.ReportedTotal != 10876 {
				t.Fatalf("unexpected reported token usage: %+v", trace.Tokens)
			}
			if trace.Tokens.ReportedReasoning == nil || *trace.Tokens.ReportedReasoning != 329 {
				t.Fatalf("reported reasoning = %v, want 329", trace.Tokens.ReportedReasoning)
			}
			if trace.Tokens.ReportedCachedInput == nil || *trace.Tokens.ReportedCachedInput != 8112 {
				t.Fatalf("reported cached input = %v, want 8112", trace.Tokens.ReportedCachedInput)
			}
			if trace.Tokens.Total() != 10876 {
				t.Fatalf("trace.Tokens.Total() = %d, want 10876 (no double counting)", trace.Tokens.Total())
			}
			if !trace.CostUnknown || trace.Cost != 0 {
				t.Fatalf("trace cost = %v unknown=%v, want unknown zero cost", trace.Cost, trace.CostUnknown)
			}

			if got.Name != "agy" {
				t.Fatalf("command name = %q, want agy", got.Name)
			}
			if !containsSubsequence(got.Args, []string{"--input-format", "stream-json", "--output-format", "stream-json", "--json-schema", schemaPath, "--disable-slash-commands"}) {
				t.Fatalf("unexpected agy args: %v", got.Args)
			}
			if !containsSubsequence(got.Args, []string{"--model", "gemini-4-hydrogen-medium"}) {
				t.Fatalf("agy args missing model: %v", got.Args)
			}
			if !containsSubsequence(got.Args, []string{"--effort", "high"}) {
				t.Fatalf("agy args missing effort: %v", got.Args)
			}

			lines := strings.Split(strings.TrimSuffix(got.Stdin, "\n"), "\n")
			if len(lines) != 1 || !strings.HasSuffix(got.Stdin, "\n") {
				t.Fatalf("stream-json stdin must be a single NDJSON line ending in newline, got %q", got.Stdin)
			}
			if strings.Contains(got.Stdin, `\u003c`) || strings.Contains(got.Stdin, `\u0026`) {
				t.Fatalf("stream-json stdin should not HTML-escape diff characters: %q", got.Stdin)
			}
			var inEvent struct {
				Event   string `json:"event"`
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &inEvent); err != nil {
				t.Fatalf("decode stream-json stdin: %v", err)
			}
			if inEvent.Event != "user" {
				t.Fatalf("stdin event = %q, want user", inEvent.Event)
			}
			for _, want := range []string{"system", "user diff: a < b && c > d", "Return only a JSON object", "`generate_commit`"} {
				if !strings.Contains(inEvent.Message.Content, want) {
					t.Fatalf("stdin prompt missing %q: %q", want, inEvent.Message.Content)
				}
			}
			for _, forbidden := range []string{"JSON schema:", `"properties"`, `"action"`, `"subject"`, `"body"`} {
				if strings.Contains(inEvent.Message.Content, forbidden) {
					t.Fatalf("stdin prompt duplicated schema fragment %q: %q", forbidden, inEvent.Message.Content)
				}
			}
			if _, err := os.Stat(schemaPath); !os.IsNotExist(err) {
				t.Fatalf("schema file should be cleaned up, stat err: %v", err)
			}
		})
	}
}

func TestCLIInvokerAntigravity_LargeSchemaDoesNotGrowStdin(t *testing.T) {
	const propertyCount = 512
	const toolName = "schema_size_invariant"

	smallTool := tools.Definition{
		Name: toolName,
		Parameters: tools.ObjectSchema(map[string]tools.Property{
			"field_0000": tools.StringProperty("small field"),
		}, "field_0000"),
	}
	largeProperties := make(map[string]tools.Property, propertyCount)
	largeRequired := make([]string, 0, propertyCount)
	largeOutput := make(map[string]string, propertyCount)
	for i := 0; i < propertyCount; i++ {
		name := fmt.Sprintf("field_%04d", i)
		largeProperties[name] = tools.StringProperty(strings.Repeat("large schema description ", 4))
		largeRequired = append(largeRequired, name)
		largeOutput[name] = "value"
	}
	largeTool := tools.Definition{
		Name:       toolName,
		Parameters: tools.ObjectSchema(largeProperties, largeRequired...),
	}
	largePayload, err := json.Marshal(largeOutput)
	if err != nil {
		t.Fatalf("marshal large output: %v", err)
	}

	type measurement struct {
		stdin       string
		schemaBytes int
	}
	invoke := func(tool tools.Definition, structured json.RawMessage) measurement {
		t.Helper()
		var got measurement
		inv, err := NewCLIInvoker(CLIInvokerConfig{
			Backend: CLIBackendAntigravity,
			TempDir: t.TempDir(),
			Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
				paths := flagValues(cmd.Args, "--json-schema")
				if len(paths) != 1 {
					t.Fatalf("json-schema paths = %v, want exactly one", paths)
				}
				schemaData, err := os.ReadFile(paths[0])
				if err != nil {
					t.Fatalf("read schema: %v", err)
				}
				got = measurement{stdin: cmd.Stdin, schemaBytes: len(schemaData)}
				line := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","structured_output":%s}}`+"\n", structured)
				return CLICommandResult{Stdout: []byte(line)}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewCLIInvoker: %v", err)
		}
		result, _, err := inv.Invoke(context.Background(), "fixed system", "fixed user evidence", tool, nil)
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		if result == nil || result.ToolCall == nil {
			t.Fatalf("missing tool call: %+v", result)
		}
		return got
	}

	small := invoke(smallTool, json.RawMessage(`{"field_0000":"value"}`))
	large := invoke(largeTool, largePayload)
	if small.stdin != large.stdin {
		t.Fatalf("Antigravity stdin changed with schema size: small=%d bytes large=%d bytes", len(small.stdin), len(large.stdin))
	}
	if large.schemaBytes <= small.schemaBytes {
		t.Fatalf("large schema file = %d bytes, want greater than small schema file %d", large.schemaBytes, small.schemaBytes)
	}
}

func TestCLIInvokerAntigravity_RejectsReservedExtraArgsBeforeEffects(t *testing.T) {
	tests := []struct {
		name      string
		extraArgs []string
		wantFlag  string
	}{
		{name: "json-schema separate", extraArgs: []string{"--json-schema", "other.json"}, wantFlag: "--json-schema"},
		{name: "json-schema equals", extraArgs: []string{"--json-schema=other.json"}, wantFlag: "--json-schema"},
		{name: "input-format separate", extraArgs: []string{"--input-format", "text"}, wantFlag: "--input-format"},
		{name: "input-format equals", extraArgs: []string{"--input-format=text"}, wantFlag: "--input-format"},
		{name: "output-format separate", extraArgs: []string{"--output-format", "text"}, wantFlag: "--output-format"},
		{name: "output-format equals", extraArgs: []string{"--output-format=json"}, wantFlag: "--output-format"},
		{name: "short prompt", extraArgs: []string{"-p", "override"}, wantFlag: "-p"},
		{name: "long print", extraArgs: []string{"--print", "override"}, wantFlag: "--print"},
		{name: "long prompt equals", extraArgs: []string{"--prompt=override"}, wantFlag: "--prompt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			runnerCalls := 0
			inv, err := NewCLIInvoker(CLIInvokerConfig{
				Backend:   CLIBackendAntigravity,
				ExtraArgs: tt.extraArgs,
				TempDir:   tempDir,
				Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
					runnerCalls++
					return CLICommandResult{Stdout: []byte(`{"action":"add"}`)}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewCLIInvoker: %v", err)
			}

			result, trace, err := inv.Invoke(context.Background(), "system", "user", testCLITool(), nil)
			if err == nil || !strings.Contains(err.Error(), "conflicts with reserved "+tt.wantFlag) {
				t.Fatalf("Invoke error = %v, want reserved %s rejection", err, tt.wantFlag)
			}
			if result != nil {
				t.Fatalf("result = %+v, want nil", result)
			}
			if trace == nil || trace.Error == "" || len(trace.ToolCalls) != 0 {
				t.Fatalf("failure trace should record rejection without tool call: %+v", trace)
			}
			if runnerCalls != 0 {
				t.Fatalf("runner calls = %d, want zero", runnerCalls)
			}
			entries, err := os.ReadDir(tempDir)
			if err != nil {
				t.Fatalf("read temp dir: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("temp artifacts = %v, want none", entries)
			}
		})
	}
}

func TestCLIInvokerAntigravity_OutputFormats(t *testing.T) {
	tests := []struct {
		name          string
		stdout        string
		wantAction    string
		wantEstimated bool
		wantErr       string
	}{
		{
			name: "stream-json falls back to fenced JSON in response",
			stdout: strings.Join([]string{
				`{"event":"init","conversation_id":"c1","init":{"cwd":"/repo"}}`,
				`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"Sure:\n` + "```json\\n{\\\"action\\\":\\\"fix\\\",\\\"subject\\\":\\\"ok\\\",\\\"body\\\":[]}\\n```" + `","usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}`,
			}, "\n"),
			wantAction:    "fix",
			wantEstimated: false,
		},
		{
			name:          "single json envelope with structured_output",
			stdout:        `{"conversation_id":"c2","status":"SUCCESS","response":"{\"action\":\"ignored\"}","structured_output":{"action":"refactor","subject":"clean","body":[]},"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}`,
			wantAction:    "refactor",
			wantEstimated: false,
		},
		{
			name:          "single json envelope without structured_output unwraps response",
			stdout:        `{"conversation_id":"c3","status":"SUCCESS","response":"{\"action\":\"docs\",\"subject\":\"readme\",\"body\":[]}"}`,
			wantAction:    "docs",
			wantEstimated: true,
		},
		{
			name:          "plain text raw JSON",
			stdout:        `{"action":"add","subject":"plain","body":[]}`,
			wantAction:    "add",
			wantEstimated: true,
		},
		{
			name:          "plain text prose with fenced JSON",
			stdout:        "Here is the payload:\n```json\n{\"action\":\"test\",\"subject\":\"fenced\",\"body\":[]}\n```\n",
			wantAction:    "test",
			wantEstimated: true,
		},
		{
			name:    "stream-json error status fails closed",
			stdout:  `{"event":"result","result":{"conversation_id":"c4","status":"ERROR","response":"","error":"invalid model selection"}}`,
			wantErr: "status=ERROR: invalid model selection",
		},
		{
			name:    "stream-json print_timeout finished_reason fails closed",
			stdout:  `{"event":"result","result":{"conversation_id":"c5","status":"SUCCESS","finished_reason":"print_timeout","response":"{\"action\":\"add\"}"}}`,
			wantErr: "finished_reason=print_timeout",
		},
		{
			name:    "stream-json missing terminal result fails closed",
			stdout:  "{\"event\":\"init\",\"conversation_id\":\"c6\"}\n{\"event\":\"step_update\",\"step_update\":{\"step_type\":\"agent_response\",\"text_delta\":\"{\\\"action\\\":\\\"add\\\"}\"}}\n",
			wantErr: "no terminal result event",
		},
		{
			name:    "json envelope prose-only response fails closed without leaking envelope",
			stdout:  `{"conversation_id":"c7","status":"SUCCESS","response":"I cannot produce JSON right now."}`,
			wantErr: "extract JSON object from Antigravity response",
		},
		{
			name:    "json error envelope fails closed",
			stdout:  `{"conversation_id":"","status":"ERROR","response":"","error":"authentication required"}`,
			wantErr: "authentication required",
		},
		{
			name:    "malformed JSON fails closed",
			stdout:  `{"action":`,
			wantErr: "parse antigravity CLI JSON output",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := NewCLIInvoker(CLIInvokerConfig{
				Backend: CLIBackendAntigravity,
				TempDir: t.TempDir(),
				Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
					return CLICommandResult{Stdout: []byte(tt.stdout)}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewCLIInvoker: %v", err)
			}

			result, trace, err := inv.Invoke(context.Background(), "system", "user", testCLITool(), nil)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Invoke error = %v, want substring %q", err, tt.wantErr)
				}
				if result != nil {
					t.Fatalf("result = %+v, want nil on failure", result)
				}
				if trace == nil || trace.Error == "" || len(trace.ToolCalls) != 0 {
					t.Fatalf("failure trace should record error without tool call: %+v", trace)
				}
				return
			}
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			var payload struct {
				Action string `json:"action"`
			}
			if err := result.ToolCall.Unmarshal(&payload); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			if payload.Action != tt.wantAction {
				t.Fatalf("action = %q, want %q", payload.Action, tt.wantAction)
			}
			if trace.Tokens.Estimated != tt.wantEstimated {
				t.Fatalf("trace.Tokens.Estimated = %v, want %v", trace.Tokens.Estimated, tt.wantEstimated)
			}
		})
	}
}

func TestCLIInvokerAntigravity_ModelAndEffortArgs(t *testing.T) {
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		for _, modelID := range []string{"", "gemini-4-neon-high"} {
			t.Run(effort+"/"+modelID, func(t *testing.T) {
				inv, err := NewCLIInvoker(CLIInvokerConfig{
					Backend:         CLIBackendAntigravity,
					Model:           modelID,
					ReasoningEffort: effort,
					TempDir:         t.TempDir(),
				})
				if err != nil {
					t.Fatal(err)
				}
				cmd, cleanup, err := inv.buildAntigravityCommand(testCLITool(), "prompt", []byte(`{"type":"object"}`))
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				if modelID != "" && !containsSubsequence(cmd.Args, []string{"--model", modelID}) {
					t.Fatalf("explicit model missing: %v", cmd.Args)
				}
				if modelID == "" && len(flagValues(cmd.Args, "--model")) != 0 {
					t.Fatalf("default model should be omitted: %v", cmd.Args)
				}
				if effort != "" && !containsSubsequence(cmd.Args, []string{"--effort", effort}) {
					t.Fatalf("effort missing: %v", cmd.Args)
				}
				if effort == "" && len(flagValues(cmd.Args, "--effort")) != 0 {
					t.Fatalf("unset effort should be omitted: %v", cmd.Args)
				}
			})
		}
	}

	t.Run("minimal effort ignored with debug log", func(t *testing.T) {
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(previous) })

		inv, err := NewCLIInvoker(CLIInvokerConfig{
			Backend:         CLIBackendAntigravity,
			ReasoningEffort: "minimal",
			TempDir:         t.TempDir(),
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd, cleanup, err := inv.buildAntigravityCommand(testCLITool(), "prompt", []byte(`{"type":"object"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		if len(flagValues(cmd.Args, "--effort")) != 0 || !strings.Contains(logs.String(), "ignores unsupported reasoning effort") {
			t.Fatalf("unexpected minimal effort handling: args=%v logs=%s", cmd.Args, logs.String())
		}
	})
}

func TestCLIInvokerAntigravity_NotFoundErrorIsActionable(t *testing.T) {
	t.Run("injected ErrNotFound", func(t *testing.T) {
		inv, err := NewCLIInvoker(CLIInvokerConfig{
			Backend: CLIBackendAgy,
			TempDir: t.TempDir(),
			Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
				return CLICommandResult{}, &exec.Error{Name: cmd.Name, Err: exec.ErrNotFound}
			},
		})
		if err != nil {
			t.Fatalf("NewCLIInvoker: %v", err)
		}

		_, _, err = inv.Invoke(context.Background(), "system", "user", testCLITool(), nil)
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("error = %v, want wrapped exec.ErrNotFound", err)
		}
		for _, want := range []string{`command "agy" not found`, "https://antigravity.google/cli/install.sh", "BUCKLEY_AGY_COMMAND", "BUCKLEY_ANTIGRAVITY_COMMAND"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("real missing binary", func(t *testing.T) {
		inv, err := NewCLIInvoker(CLIInvokerConfig{
			Backend: CLIBackendAntigravity,
			Command: "buckley-nonexistent-agy-binary-for-test",
			TempDir: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("NewCLIInvoker: %v", err)
		}

		_, _, err = inv.Invoke(context.Background(), "system", "user", testCLITool(), nil)
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("error = %v, want wrapped exec.ErrNotFound", err)
		}
		if !strings.Contains(err.Error(), "https://antigravity.google/cli/install.sh") {
			t.Fatalf("error = %q, want actionable install guidance", err.Error())
		}
	})
}

func TestCLIInvokerAntigravity_NonZeroExitSurfacesEnvelopeError(t *testing.T) {
	inv, err := NewCLIInvoker(CLIInvokerConfig{
		Backend: CLIBackendAntigravity,
		TempDir: t.TempDir(),
		Runner: func(ctx context.Context, cmd CLICommand) (CLICommandResult, error) {
			return CLICommandResult{
				Stdout: []byte(`{"event":"result","result":{"status":"ERROR","response":"","error":"invalid model selection (--model \"bad\")"}}` + "\n"),
				Stderr: []byte("error: model bad not found\n"),
			}, errors.New("exit status 1")
		},
	})
	if err != nil {
		t.Fatalf("NewCLIInvoker: %v", err)
	}

	_, _, err = inv.Invoke(context.Background(), "system", "user", testCLITool(), nil)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"status=ERROR: invalid model selection", "exit status 1", "stderr:"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}
}

func flagValues(args []string, flagName string) []string {
	var values []string
	prefix := flagName + "="
	for i, arg := range args {
		if strings.HasPrefix(arg, prefix) {
			values = append(values, strings.TrimPrefix(arg, prefix))
			continue
		}
		if arg != flagName {
			continue
		}
		if i+1 >= len(args) {
			values = append(values, "")
			continue
		}
		values = append(values, args[i+1])
	}
	return values
}

func TestCLIInvokerAntigravity_SubprocessRoundTrip(t *testing.T) {
	binDir := t.TempDir()
	stubPath := binDir + "/agy-stub"
	script := `#!/bin/sh
set -eu
schema_path=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --json-schema)
      schema_path="$2"
      shift 2
      ;;
    *)
      shift
      ;;
  esac
done
[ -n "$schema_path" ] && [ -f "$schema_path" ]
stdin_line=$(cat)
case "$stdin_line" in
  *'"event":"user"'*) ;;
  *) echo "bad stdin: $stdin_line" >&2; exit 2 ;;
esac
echo "diagnostic notice on stderr" >&2
printf '%s\n' '{"event":"init","conversation_id":"sub-1","init":{"cwd":"."}}'
printf '%s\n' '{"event":"result","result":{"conversation_id":"sub-1","status":"SUCCESS","response":"{\"action\":\"add\",\"subject\":\"stub\",\"body\":[\"from subprocess\"]}","structured_output":{"action":"add","subject":"stub","body":["from subprocess"]},"usage":{"input_tokens":42,"output_tokens":11,"total_tokens":53}}}'
`
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub script: %v", err)
	}

	inv, err := NewCLIInvoker(CLIInvokerConfig{
		Backend:         CLIBackendAgy,
		Command:         stubPath,
		Model:           "gemini-4-hydrogen-medium",
		ReasoningEffort: "low",
		TempDir:         t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewCLIInvoker: %v", err)
	}

	result, trace, err := inv.Invoke(context.Background(), "system", "staged diff", testCLITool(), nil)
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	var payload struct {
		Action  string   `json:"action"`
		Subject string   `json:"subject"`
		Body    []string `json:"body"`
	}
	if err := result.ToolCall.Unmarshal(&payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload.Action != "add" || payload.Subject != "stub" || len(payload.Body) != 1 || payload.Body[0] != "from subprocess" {
		t.Fatalf("payload = %+v", payload)
	}
	if trace.Tokens.Input != 42 || trace.Tokens.Output != 11 || trace.Tokens.Estimated {
		t.Fatalf("unexpected trace tokens: %+v", trace.Tokens)
	}
}
