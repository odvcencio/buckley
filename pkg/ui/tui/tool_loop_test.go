package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/fluffyui/backend/sim"
)

func TestModelProcessStatus(t *testing.T) {
	got := modelProcessStatus("z-ai/glm-5.2", 0, 12, nil)
	if got != "Thinking with z-ai/glm-5.2 - round 1, 12 tools, type to steer" {
		t.Fatalf("modelProcessStatus() = %q", got)
	}

	got = modelProcessStatus("very/long-model-name-that-will-not-fit-in-the-status-bar", 1, 0, nil)
	if !strings.HasPrefix(got, "Thinking after tools with very/long-model-name") {
		t.Fatalf("unexpected model process status: %q", got)
	}
	if !strings.Contains(got, "round 2") {
		t.Fatalf("expected round indicator in status: %q", got)
	}
}

func TestModelFinishReasonNotice(t *testing.T) {
	if got := modelFinishReasonNotice("stop"); got != "" {
		t.Fatalf("stop should not produce a notice, got %q", got)
	}

	got := modelFinishReasonNotice("length")
	if !strings.Contains(got, "output token limit") {
		t.Fatalf("length notice should mention output token limit, got %q", got)
	}
	if status := readyStatusForFinishReason("length"); status != "Ready - output token limit reached" {
		t.Fatalf("ready status for length = %q", status)
	}

	got = modelFinishReasonNotice("content_filter")
	if !strings.Contains(got, "content_filter") {
		t.Fatalf("content_filter notice should include reason, got %q", got)
	}

	got = modelFinishReasonNotice("loop_guard")
	if strings.Contains(got, "provider finish_reason") || !strings.Contains(got, "harness") {
		t.Fatalf("loop_guard must be identified as harness-owned, got %q", got)
	}

	got = harnessStopReasonNotice("tool loop exceeded the 32-round harness limit")
	if !strings.Contains(got, "32-round") || !strings.Contains(got, "not a provider finish reason") {
		t.Fatalf("harness stop notice should preserve the exact cause, got %q", got)
	}
}

func TestShouldDisableToolsForPrompt(t *testing.T) {
	tests := []struct {
		prompt string
		want   bool
	}{
		{prompt: "continue without tools", want: true},
		{prompt: "please do a no tools follow-up", want: true},
		{prompt: "tools off for this one", want: true},
		{prompt: "continue with tools", want: false},
		{prompt: "inspect the tool registry", want: false},
		{prompt: "why do we want no tools runs?", want: false},
	}

	for _, tt := range tests {
		if got := shouldDisableToolsForPrompt(tt.prompt); got != tt.want {
			t.Fatalf("shouldDisableToolsForPrompt(%q) = %v, want %v", tt.prompt, got, tt.want)
		}
	}
}

func TestConsumeDisableToolsNextTurn(t *testing.T) {
	ctrl := &Controller{}
	sess := &SessionState{DisableToolsNextTurn: true}

	if !ctrl.consumeDisableToolsNextTurn(sess) {
		t.Fatal("expected first consume to disable tools")
	}
	if ctrl.consumeDisableToolsNextTurn(sess) {
		t.Fatal("expected second consume to be false")
	}
}

func TestHandleToolLoopModelError_RetriesWithoutTools(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	ctrl := &Controller{app: app}
	state := &toolLoopState{useTools: true}

	if err := ctrl.handleToolLoopModelError(fmt.Errorf("model does not support tool calling"), state); err != nil {
		t.Fatalf("expected unsupported tools error to be consumed, got %v", err)
	}
	if state.useTools {
		t.Fatal("useTools should be disabled after unsupported tools error")
	}
	select {
	case msg := <-app.messages:
		status, ok := msg.(StatusMsg)
		if !ok || status.Text != "Retrying without tools" {
			t.Fatalf("posted message = %#v, want retrying status", msg)
		}
	default:
		t.Fatal("expected retrying status message to be posted")
	}

	if err := ctrl.handleToolLoopModelError(fmt.Errorf("provider unavailable"), state); err == nil {
		t.Fatal("non-tool errors should be returned")
	}
}

func TestBuildToolLoopRequestOmitsUnadvertisedParallelToolControl(t *testing.T) {
	ctrl := &Controller{}
	conv := conversation.New("session-1")
	conv.AddUserMessage("hello")
	sess := &SessionState{
		ID:           "session-1",
		Conversation: conv,
		ToolRegistry: tool.NewRegistry(tool.WithBuiltinFilter(func(current tool.Tool) bool {
			return current.Name() == "file_exists"
		})),
	}

	req, useTools := buildToolLoopRequestForTest(ctrl, sess, "qwen/qwen3.6-flash", true, nil)
	if !useTools || len(req.Tools) != 1 {
		t.Fatalf("expected one enabled tool, got useTools=%t tools=%d", useTools, len(req.Tools))
	}
	if req.ParallelToolCalls != nil {
		t.Fatalf("parallel_tool_calls = %v, want omitted without catalog support", req.ParallelToolCalls)
	}
}

func TestToolProgressSummariesIncludeIntentAndFailureReason(t *testing.T) {
	call := model.ToolCall{Function: model.FunctionCall{
		Name:      "run_shell",
		Arguments: `{"command":"go test ./pkg/model/..."}`,
	}}
	if got := toolCallProgressSummary(call); !strings.Contains(got, "- command: go test ./pkg/model/...") {
		t.Fatalf("tool call summary omitted intent: %q", got)
	}
	result := &builtin.Result{
		Success: false,
		Error:   "command exited with code 1",
		Data:    map[string]any{"stderr": "compile error: missing symbol"},
	}
	got := toolResultProgressSummary("run_shell", result, nil)
	if !strings.Contains(got, "compile error: missing symbol") || !strings.Contains(got, "command exited with code 1") {
		t.Fatalf("tool result summary omitted failure reason: %q", got)
	}
}

func TestToolProgressSummaryShowsSuccessfulZeroYield(t *testing.T) {
	got := toolResultProgressSummary("search_text", &builtin.Result{
		Success: true,
		Data:    map[string]any{"count": 0},
	}, nil)
	if !strings.Contains(got, "✓ search_text") || !strings.Contains(got, "0 matches") {
		t.Fatalf("zero-yield success was not visible in transcript summary: %q", got)
	}
	if strings.Contains(got, "✗") {
		t.Fatalf("zero-yield success was rendered as a failure: %q", got)
	}
}

func TestCodeModeRecoveryProgressMakesRecommendedActionProminent(t *testing.T) {
	got := codeModeRecoveryProgress("CODE MODE RECOVERY: use exec_program to inspect the repository in one bounded program")
	if !strings.Contains(got, "⚡ Code mode recommended") || !strings.Contains(got, "exec_program") {
		t.Fatalf("code mode progress = %q", got)
	}
	if stored := storedCodeModeRecovery(`{"success":true}\n\nCODE MODE RECOVERY: use exec_program`); !strings.Contains(stored, "exec_program") {
		t.Fatalf("stored code mode recovery = %q", stored)
	}
}

func TestToolLoopExecuteOneStreamsShellOutputIntoInspector(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	hub := telemetry.NewHub()
	defer hub.Close()
	bridge := NewTelemetryUIBridge(hub, app)
	ctrl := &Controller{app: app, telemetryBridge: bridge}

	registry := tool.NewRegistry(tool.WithBuiltinFilter(func(current tool.Tool) bool {
		return current.Name() == "run_shell"
	}))
	conv := conversation.New("session-1")
	sess := &SessionState{ID: "session-1", Conversation: conv, ToolRegistry: registry}

	tc := model.ToolCall{
		ID: "call-1",
		Function: model.FunctionCall{
			Name:      "run_shell",
			Arguments: `{"command":"printf 'stream test output'"}`,
		},
	}
	ctrl.toolLoopExecuteOne(context.Background(), sess, tc, 1, 1, nil, &toolLoopState{})

	record, ok := bridge.activities["call-1"]
	if !ok || !strings.Contains(record.Detail, "stream test output") {
		t.Fatalf("expected shell output streamed into inspector detail for call-1, got %+v (ok=%v)", record, ok)
	}
}

func TestWithShellOutputStreamingLeavesOtherToolsUnaffected(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	hub := telemetry.NewHub()
	defer hub.Close()
	ctrl := &Controller{app: app, telemetryBridge: NewTelemetryUIBridge(hub, app)}

	ctx := context.Background()
	tc := model.ToolCall{ID: "call-2", Function: model.FunctionCall{Name: "read_file"}}
	if got := ctrl.withShellOutputStreaming(ctx, tc); got != ctx {
		t.Fatal("non-shell tool calls should not get a shell output sink attached")
	}

	ctrl.telemetryBridge = nil
	shellCall := model.ToolCall{ID: "call-3", Function: model.FunctionCall{Name: "run_shell"}}
	if got := ctrl.withShellOutputStreaming(ctx, shellCall); got != ctx {
		t.Fatal("without a telemetry bridge, ctx should be returned unchanged")
	}
}

func TestBuildToolLoopRequestSetsParallelToolCallsWhenSupported(t *testing.T) {
	const modelID = "openrouter/test/parallel"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"test/parallel","context_length":4096,"supported_parameters":["tools","tool_choice","parallel_tool_calls"]}
		]}`)
	}))
	t.Cleanup(server.Close)

	ctrl, _ := newVariantTestController(t)
	ctrl.cfg.Models.DefaultProvider = "openrouter"
	ctrl.cfg.Models.Planning, ctrl.cfg.Models.Execution, ctrl.cfg.Models.Review = modelID, modelID, modelID
	ctrl.cfg.Providers.OpenRouter = config.ProviderSettings{Enabled: true, APIKey: "fixture", BaseURL: server.URL}
	mgr, err := model.NewManager(ctrl.cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	ctrl.modelMgr = mgr

	sess := ctrl.sessions[0]
	sess.Conversation = conversation.New("session-parallel")
	sess.Conversation.AddUserMessage("hello")
	sess.ToolRegistry = tool.NewRegistry(tool.WithBuiltinFilter(func(current tool.Tool) bool {
		return current.Name() == "file_exists"
	}))

	req, useTools := buildToolLoopRequestForTest(ctrl, sess, modelID, true, nil)
	if !useTools || len(req.Tools) != 1 {
		t.Fatalf("expected one enabled tool, got useTools=%t tools=%d", useTools, len(req.Tools))
	}
	if req.ParallelToolCalls == nil || !*req.ParallelToolCalls {
		t.Fatalf("parallel_tool_calls = %v, want true when supported by route", req.ParallelToolCalls)
	}
}

func TestStripStaleTUIChatReasoning(t *testing.T) {
	makeMsgs := func() []model.Message {
		return []model.Message{
			{Role: "user", Content: "first"},
			{
				Role:             "assistant",
				Content:          "check",
				Reasoning:        "old thought",
				ReasoningContent: true,
				ReasoningDetails: []model.ReasoningDetail{{Type: "reasoning.text", Text: "old detail"}},
				ToolCalls:        []model.ToolCall{{ID: "c1", Function: model.FunctionCall{Name: "read_file"}}},
			},
			{Role: "tool", ToolCallID: "c1", Name: "read_file", Content: "ok"},
			{
				Role:             "assistant",
				Reasoning:        "reasoning-only kept",
				ReasoningContent: true,
			},
			{
				Role:             "assistant",
				Content:          "latest",
				Reasoning:        "latest thought",
				ReasoningContent: true,
				ReasoningDetails: []model.ReasoningDetail{{Type: "reasoning.text", Text: "latest detail"}},
			},
		}
	}

	t.Run("strips older assistant turns on openrouter", func(t *testing.T) {
		in := makeMsgs()
		got := stripStaleTUIChatReasoning(in, "openrouter")
		if got[1].Reasoning != "" || got[1].ReasoningContent || len(got[1].ReasoningDetails) != 0 {
			t.Fatalf("older assistant reasoning not stripped: %+v", got[1])
		}
		if got[3].Reasoning != "reasoning-only kept" || !got[3].ReasoningContent {
			t.Fatalf("reasoning-only assistant message was altered: %+v", got[3])
		}
		if got[4].Reasoning != "latest thought" || !got[4].ReasoningContent || len(got[4].ReasoningDetails) != 1 {
			t.Fatalf("latest assistant reasoning altered: %+v", got[4])
		}
		// Original slice must not be mutated.
		if in[1].Reasoning != "old thought" {
			t.Fatalf("input slice mutated unexpectedly: %+v", in[1])
		}
	})

	for _, providerID := range []string{"openai", "anthropic", "google", "gemini"} {
		t.Run("preserves "+providerID, func(t *testing.T) {
			in := makeMsgs()
			got := stripStaleTUIChatReasoning(in, providerID)
			if !reflect.DeepEqual(got, in) {
				t.Fatalf("%s modified reasoning unexpectedly: got=%+v", providerID, got)
			}
		})
	}

	t.Run("openrouter preserves opaque encrypted reasoning details", func(t *testing.T) {
		in := []model.Message{
			{Role: "user", Content: "hi"},
			{
				Role:             "assistant",
				Content:          "plain",
				Reasoning:        "old thought",
				ReasoningDetails: []model.ReasoningDetail{{Type: "reasoning.text", Text: "old detail"}},
			},
			{
				Role:             "assistant",
				Content:          "enc",
				ReasoningDetails: []model.ReasoningDetail{{Type: "reasoning.encrypted", Format: "openai-responses-v1", Data: `{"type":"reasoning"}`}},
			},
			{
				Role:      "assistant",
				Content:   "latest",
				Reasoning: "latest thought",
			},
		}
		got := stripStaleTUIChatReasoning(in, "openrouter")
		if got[1].Reasoning != "" || len(got[1].ReasoningDetails) != 0 {
			t.Fatalf("plain reasoning not stripped: %+v", got[1])
		}
		if len(got[2].ReasoningDetails) != 1 || got[2].ReasoningDetails[0].Format != "openai-responses-v1" {
			t.Fatalf("encrypted reasoning detail must be preserved: %+v", got[2])
		}
		if got[3].Reasoning != "latest thought" {
			t.Fatalf("latest assistant reasoning altered: %+v", got[3])
		}
	})
}

type fakeConcurrentReadTool struct {
	name      string
	onExecute func(id string) (*builtin.Result, error)
}

func (f *fakeConcurrentReadTool) Name() string        { return f.name }
func (f *fakeConcurrentReadTool) Description() string { return f.name }
func (f *fakeConcurrentReadTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{
		Type: "object",
		Properties: map[string]builtin.PropertySchema{
			"id": {Type: "string"},
		},
	}
}
func (f *fakeConcurrentReadTool) Execute(params map[string]any) (*builtin.Result, error) {
	id, _ := params["id"].(string)
	return f.onExecute(id)
}

func TestToolLoopDispatch_ConcurrentReadAndSerialMutation(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	t.Cleanup(app.backend.Fini)

	var (
		mu             sync.Mutex
		events         []string
		readArrived    atomic.Int32
		activeMutating atomic.Bool
		twoReadsJoined = make(chan struct{})
	)
	var once sync.Once

	reg := tool.NewRegistry(tool.WithBuiltinFilter(func(tool.Tool) bool { return false }))
	reg.Register(&fakeConcurrentReadTool{
		name: "test_read",
		onExecute: func(id string) (*builtin.Result, error) {
			if activeMutating.Load() {
				t.Errorf("read %s ran concurrently with mutating tool", id)
			}
			mu.Lock()
			events = append(events, "start:"+id)
			mu.Unlock()
			if id == "r1" || id == "r2" {
				if readArrived.Add(1) == 2 {
					once.Do(func() { close(twoReadsJoined) })
				}
				select {
				case <-twoReadsJoined:
				case <-time.After(3 * time.Second):
					return nil, fmt.Errorf("reads %s did not run concurrently", id)
				}
			}
			mu.Lock()
			events = append(events, "end:"+id)
			mu.Unlock()
			return &builtin.Result{Success: true, Data: map[string]any{"id": id}}, nil
		},
	})
	reg.SetToolKind("test_read", "read")

	reg.Register(&fakeConcurrentReadTool{
		name: "test_edit",
		onExecute: func(id string) (*builtin.Result, error) {
			activeMutating.Store(true)
			defer activeMutating.Store(false)
			mu.Lock()
			events = append(events, "edit:"+id)
			mu.Unlock()
			return &builtin.Result{Success: true, Data: map[string]any{"id": id}}, nil
		},
	})
	reg.SetToolKind("test_edit", "edit")

	ctrl := &Controller{app: app}
	sess := &SessionState{
		ID:           "sess-dispatch",
		Conversation: conversation.New("sess-dispatch"),
		ToolRegistry: reg,
	}
	state := &toolLoopState{
		sessionID:    "sess-dispatch",
		toolsOffered: true,
	}

	calls := []model.ToolCall{
		{ID: "c1", Function: model.FunctionCall{Name: "test_read", Arguments: `{"id":"r1"}`}},
		{ID: "c2", Function: model.FunctionCall{Name: "test_read", Arguments: `{"id":"r2"}`}},
		{ID: "c3", Function: model.FunctionCall{Name: "test_edit", Arguments: `{"id":"e1"}`}},
		{ID: "c4", Function: model.FunctionCall{Name: "test_read", Arguments: `{"id":"r3"}`}},
	}

	outcomes, err := ctrl.dispatchToolLoopCalls(context.Background(), sess, nil, state, calls)
	if err != nil {
		t.Fatalf("dispatchToolLoopCalls: %v", err)
	}
	if len(outcomes) != 4 {
		t.Fatalf("outcomes len = %d, want 4", len(outcomes))
	}
	for i, wantID := range []string{"r1", "r2", "e1", "r3"} {
		if !outcomes[i].Success || !strings.Contains(outcomes[i].Content, wantID) {
			t.Fatalf("outcome[%d] = %+v, want success containing %q", i, outcomes[i], wantID)
		}
	}

	// Verify r1 and r2 both finished before e1 started, and e1 ran before r3.
	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	if len(gotEvents) != 7 {
		t.Fatalf("events = %v, want 7 events", gotEvents)
	}
	if gotEvents[4] != "edit:e1" || gotEvents[5] != "start:r3" || gotEvents[6] != "end:r3" {
		t.Fatalf("unexpected ordering in events: %v", gotEvents)
	}
}
