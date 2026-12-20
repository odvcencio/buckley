package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/subagent"
)

func TestDiffCheckpointFolder_DisabledByDefaultAndGatedBy256KiBFloor(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "foo.go"), []byte("package demo\nfunc Foo() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := overlay.PrepareSession(dir, []string{"foo.go"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	hostPath, _, err := sess.ResolveHostPath("foo.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostPath, []byte("package demo\nfunc Foo() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	conv := conversation.New("fold-floor")
	conv.AddSystemMessage("sys")
	conv.AddUserMessage("task")
	base := len(conv.Messages)
	conv.AddToolCallMessage([]model.ToolCall{{ID: "tc1", Type: "function", Function: model.FunctionCall{Name: "read_file"}}})
	conv.AddToolResponseMessage("tc1", "read_file", "small contents")

	// Default overlay folder must be disabled.
	defaultFolder := newDiffCheckpointFolderFromEnv(nil, true)
	if defaultFolder.foldEveryToolCalls != 0 {
		t.Fatalf("default foldEveryToolCalls = %d, want 0", defaultFolder.foldEveryToolCalls)
	}
	for i := 0; i < 20; i++ {
		defaultFolder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})
	}
	if defaultFolder.MaybeFold(conv, sess, base) {
		t.Fatal("default overlay folder must not fold")
	}

	// Explicit fold threshold still respects 256 KiB tail floor.
	explicitFolder := newDiffCheckpointFolderFromEnv(map[string]string{"BUCKLEY_CONTEXT_FOLD_TOOL_CALLS": "2"}, true)
	explicitFolder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})
	explicitFolder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})
	if explicitFolder.MaybeFold(conv, sess, base) {
		t.Fatal("explicit folder must not fold history under 256 KiB")
	}

	// Once tail exceeds 256 KiB, explicit folder folds cleanly.
	conv.AddToolResponseMessage("tc2", "read_file", strings.Repeat("x", defaultMinFoldHistoryBytes+1024))
	explicitFolder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})
	explicitFolder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})
	if !explicitFolder.MaybeFold(conv, sess, base) {
		t.Fatal("explicit folder should fold history above 256 KiB")
	}
}

func TestFormatInProcToolOutput_UsesDisplayDataWhenAbridged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.txt")
	var b strings.Builder
	for i := 1; i <= 800; i++ {
		fmt.Fprintf(&b, "line-%04d %s\n", i, strings.Repeat("a", 50))
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := (&ReadFileTool{}).Execute(map[string]any{
		"path":       path,
		"start_line": 700,
		"end_line":   720,
	})
	if err != nil {
		t.Fatalf("ReadFileTool: %v", err)
	}
	if !res.ShouldAbridge || len(res.DisplayData) == 0 {
		t.Fatalf("expected abridged read_file result with DisplayData, got ShouldAbridge=%v len=%d", res.ShouldAbridge, len(res.DisplayData))
	}
	out := formatInProcToolOutput(res, nil)
	if !strings.Contains(out, "line-0700") || !strings.Contains(out, "line-0720") {
		t.Fatalf("formatted output missing requested range 700..720:\n%s", out[:min(len(out), 400)])
	}
	if strings.Contains(out, "line-0001") {
		t.Fatalf("formatted output leaked start of file instead of requested DisplayData range")
	}
}

func TestSwarmInProc_OverlayEditThenRepeatedReadsTripsRepeatGuard(t *testing.T) {
	workDir := t.TempDir()
	target := filepath.Join(workDir, "pkg", "a", "a.go")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("package a\nfunc Alpha() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := overlay.PrepareSession(workDir, []string{"pkg/a/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	calls := 0
	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{onCall: func(_ context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error) {
				calls++
				if req.ToolChoice == "none" || len(req.Tools) == 0 {
					return inProcFinalResponse("stopped on repeat guard", 20, 10), nil
				}
				if callIdx == 0 {
					return inProcToolCallResponse("e1", "edit_file", map[string]any{
						"path":       "pkg/a/a.go",
						"old_string": "return 1",
						"new_string": "return 2",
					}, "tool_calls", 30, 10), nil
				}
				return inProcToolCallResponse(fmt.Sprintf("r%d", callIdx), "read_file", map[string]any{
					"path": "pkg/a/a.go",
				}, "tool_calls", 30, 10), nil
			}}
		},
	}

	req := subagent.Request{
		ID:              "run-repeat-loop",
		ParentSessionID: "sess-1",
		Model:           "mock/luna",
		Task:            "Edit Alpha and stop",
		Isolation:       overlay.ModeOverlay,
		AllowedTools:    []string{"read_file", "edit_file"},
		WorkspaceClaims: []string{"pkg/a/a.go"},
		Budget:          agentcoord.Budget{MaxModelRequests: 0, MaxToolCalls: 0},
	}
	out, runErr := runner.runInProcess(context.Background(), req, subagent.ChildContractFromRequest(req), workDir, sess, nil, nil, nil, nil, nil, nil)
	if out.SpoolPath != "" {
		_ = os.Remove(out.SpoolPath)
	}
	if runErr == nil {
		t.Fatal("expected repeat guard to stop runaway read loop after overlay edit")
	}
	if calls > 10 {
		t.Fatalf("model called %d times, want <= 10 (repeat guard should stop loop early)", calls)
	}
	msg := runErr.Error()
	if !strings.Contains(msg, "exact_repeat") && !strings.Contains(msg, "outcome_repeat") && !strings.Contains(msg, "action_cycle") {
		t.Fatalf("unexpected error (want repeat guard kind): %v", runErr)
	}
}

func TestSwarmInProc_WritableWorkerStopsOnReadOnlyStagnationBudget(t *testing.T) {
	workDir := t.TempDir()
	for i := 0; i < 100; i++ {
		if err := os.WriteFile(filepath.Join(workDir, fmt.Sprintf("f%03d.txt", i)), []byte(fmt.Sprintf("content-%03d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	makeRunner := func() *buckleySubagentRunner {
		return &buckleySubagentRunner{
			workDir:       workDir,
			executionMode: executionModeInProc,
			modelCallerFactory: func(_ string) agentloop.ModelCaller {
				return &scriptedInProcCaller{onCall: func(_ context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error) {
					if req.ToolChoice == "none" || len(req.Tools) == 0 {
						return inProcFinalResponse("done", 10, 5), nil
					}
					if callIdx >= 90 {
						return inProcFinalResponse("finished reading all files", 10, 5), nil
					}
					return inProcToolCallResponse(fmt.Sprintf("r%03d", callIdx), "read_file", map[string]any{
						"path": fmt.Sprintf("f%03d.txt", callIdx),
					}, "tool_calls", 10, 5), nil
				}}
			},
		}
	}

	// Writable worker must trip read_only_budget at 80 calls.
	writeReq := subagent.Request{
		ID:              "run-ro-budget-write",
		ParentSessionID: "sess-1",
		Model:           "mock/writer",
		Task:            "Read then edit",
		AllowedTools:    []string{"read_file", "edit_file"},
		Budget:          agentcoord.Budget{MaxModelRequests: 0, MaxToolCalls: 0},
	}
	if out, err := makeRunner().runInProcess(context.Background(), writeReq, subagent.ChildContractFromRequest(writeReq), workDir, nil, nil, nil, nil, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "read_only_budget") {
		if out.SpoolPath != "" {
			_ = os.Remove(out.SpoolPath)
		}
		t.Fatalf("writable worker err = %v, want read_only_budget error", err)
	}

	// Read-only worker must NOT trip read_only_budget.
	roReq := subagent.Request{
		ID:              "run-ro-budget-readonly",
		ParentSessionID: "sess-1",
		Model:           "mock/reader",
		Task:            "Read all files",
		AllowedTools:    []string{"read_file"},
		Budget:          agentcoord.Budget{MaxModelRequests: 0, MaxToolCalls: 0},
	}
	out, err := makeRunner().runInProcess(context.Background(), roReq, subagent.ChildContractFromRequest(roReq), workDir, nil, nil, nil, nil, nil, nil, nil)
	if out.SpoolPath != "" {
		_ = os.Remove(out.SpoolPath)
	}
	if err != nil {
		t.Fatalf("read-only worker should not hit read_only_budget, got: %v", err)
	}
}
