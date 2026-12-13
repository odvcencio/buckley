package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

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
