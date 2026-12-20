package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/subagent"
)

func TestDetectDeclaredIncompleteStatus_Cases(t *testing.T) {
	tests := []struct {
		name   string
		answer string
		want   string
		ok     bool
	}{
		{name: "plain incomplete", answer: "Status: Incomplete\nRan out of calls.", want: "incomplete", ok: true},
		{name: "bold blocked", answer: "**Status:** Blocked — waiting on schema", want: "blocked", ok: true},
		{name: "heading failed", answer: "## Status: FAILED", want: "failed", ok: true},
		{name: "lowercase partial", answer: "\n\nstatus: partial", want: "partial", ok: true},
		{name: "aborted after intro", answer: "Summary:\n- Status: aborted", want: "aborted", ok: true},
		{name: "unfinished", answer: "> Status: `unfinished`", want: "unfinished", ok: true},
		{name: "complete", answer: "Status: Complete\nAll tests pass.", want: "", ok: false},
		{name: "done", answer: "Status: Done", want: "", ok: false},
		{name: "prose mention ignored", answer: "Fixed the bug where Status: Incomplete was logged.", want: "", ok: false},
		{name: "fenced code ignored", answer: "```text\nStatus: Incomplete\n```", want: "", ok: false},
		{name: "after fifth line ignored", answer: "1\n2\n3\n4\n5\nStatus: Incomplete", want: "", ok: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := detectDeclaredIncompleteStatus(tc.answer)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("detectDeclaredIncompleteStatus(%q) = (%q, %v), want (%q, %v)", tc.answer, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSwarmInProc_ToolCallLimitDoesNotCompleteOrPromote(t *testing.T) {
	workDir := t.TempDir()
	pkgDir := filepath.Join(workDir, "pkg", "a")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(pkgDir, "a.go")
	if err := os.WriteFile(goFile, []byte("package a\n\nfunc Alpha() string { return \"old\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reconciler, err := overlay.NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	batch := &swarmOverlayBatch{
		reconciler:    reconciler,
		executionMode: executionModeInProc,
	}
	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		activeBatch:   batch,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{onCall: func(_ context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error) {
				if req.ToolChoice == "none" || len(req.Tools) == 0 {
					return inProcFinalResponse("Status: Incomplete — reached tool call limit.", 30, 10), nil
				}
				switch callIdx {
				case 0:
					return inProcToolCallResponse("e1", "edit_file", map[string]any{
						"path":       "pkg/a/a.go",
						"old_string": `return "old"`,
						"new_string": `return "partial"`,
					}, "tool_calls", 40, 20), nil
				default:
					return inProcToolCallResponse("r1", "read_file", map[string]any{
						"path": "pkg/a/a.go",
					}, "tool_calls", 40, 20), nil
				}
			}}
		},
	}

	req := subagent.Request{
		ID:              "run-limit-1",
		TaskID:          "task-limit-1",
		ParentSessionID: "sess-1",
		Model:           "mock/limit",
		Task:            "Update Alpha",
		Isolation:       overlay.ModeOverlay,
		AllowedTools:    []string{"read_file", "edit_file"},
		WorkspaceClaims: []string{"pkg/a/a.go"},
		Budget:          agentcoord.Budget{MaxModelRequests: 5, MaxToolCalls: 1},
	}
	out, runErr := runner.runCaptured(context.Background(), req, nil, nil)
	if out.SpoolPath != "" {
		defer os.Remove(out.SpoolPath)
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "tool_call_limit") {
		t.Fatalf("runCaptured err = %v, want tool_call_limit error", runErr)
	}
	if !strings.Contains(out.Preview, "Status: Incomplete") || out.Usage == nil {
		t.Fatalf("expected preserved preview and usage on guard stop, got %+v", out)
	}
	if hostRaw, _ := os.ReadFile(goFile); strings.Contains(string(hostRaw), "partial") {
		t.Fatalf("host file mutated despite tool_call_limit: %s", string(hostRaw))
	}
	partials := batch.takePartialChanges(req.TaskID)
	batch.mu.Lock()
	receipts := len(batch.workerReceipts)
	batch.mu.Unlock()
	if len(partials) == 0 {
		t.Fatal("expected partial overlay changes to be recorded for retry seeding")
	}
	if receipts != 0 {
		t.Fatalf("expected 0 staged overlay receipts, got %d", receipts)
	}
}

func TestSwarmInProc_DeclaredIncompleteStatusBlocksOverlayPromotion(t *testing.T) {
	workDir := t.TempDir()
	pkgDir := filepath.Join(workDir, "pkg", "a")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(pkgDir, "a.go")
	if err := os.WriteFile(goFile, []byte("package a\n\nfunc Alpha() string { return \"old\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reconciler, err := overlay.NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	batch := &swarmOverlayBatch{
		reconciler:    reconciler,
		executionMode: executionModeInProc,
	}
	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		activeBatch:   batch,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{onCall: func(_ context.Context, callIdx int, _ model.ChatRequest) (*model.ChatResponse, error) {
				if callIdx == 0 {
					return inProcToolCallResponse("e1", "edit_file", map[string]any{
						"path":       "pkg/a/a.go",
						"old_string": `return "old"`,
						"new_string": `return "halfdone"`,
					}, "tool_calls", 40, 20), nil
				}
				return inProcFinalResponse("Status: Incomplete\nOnly 1/3 done.", 40, 10), nil
			}}
		},
	}
	req := subagent.Request{
		ID:              "run-decl-inc-1",
		TaskID:          "task-decl-inc-1",
		ParentSessionID: "sess-1",
		Model:           "mock/decl",
		Task:            "Update Alpha",
		Isolation:       overlay.ModeOverlay,
		AllowedTools:    []string{"read_file", "edit_file"},
		WorkspaceClaims: []string{"pkg/a/a.go"},
		Budget:          agentcoord.Budget{MaxModelRequests: 5},
	}
	out, runErr := runner.runCaptured(context.Background(), req, nil, nil)
	if out.SpoolPath != "" {
		defer os.Remove(out.SpoolPath)
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "incomplete") {
		t.Fatalf("runCaptured err = %v, want declared incomplete error", runErr)
	}
	if hostRaw, _ := os.ReadFile(goFile); strings.Contains(string(hostRaw), "halfdone") {
		t.Fatalf("host file mutated despite declared incomplete status: %s", string(hostRaw))
	}
	partials := batch.takePartialChanges(req.TaskID)
	batch.mu.Lock()
	receipts := len(batch.workerReceipts)
	batch.mu.Unlock()
	if len(partials) == 0 {
		t.Fatal("expected partial changes recorded on declared incomplete status")
	}
	if receipts != 0 {
		t.Fatalf("expected 0 staged overlay receipts, got %d", receipts)
	}
}

func TestSwarmInProc_NormalCompletionPromotesCleanly(t *testing.T) {
	workDir := t.TempDir()
	pkgDir := filepath.Join(workDir, "pkg", "a")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(pkgDir, "a.go")
	if err := os.WriteFile(goFile, []byte("package a\n\nfunc Alpha() string { return \"old\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{onCall: func(_ context.Context, callIdx int, _ model.ChatRequest) (*model.ChatResponse, error) {
				if callIdx == 0 {
					return inProcToolCallResponse("e1", "edit_file", map[string]any{
						"path":       "pkg/a/a.go",
						"old_string": `return "old"`,
						"new_string": `return "done"`,
					}, "tool_calls", 40, 20), nil
				}
				return inProcFinalResponse("Status: Complete\nAll tests pass.", 40, 10), nil
			}}
		},
	}
	req := subagent.Request{
		ID:              "run-ok-1",
		TaskID:          "task-ok-1",
		ParentSessionID: "sess-1",
		Model:           "mock/ok",
		Task:            "Update Alpha",
		Isolation:       overlay.ModeOverlay,
		AllowedTools:    []string{"read_file", "edit_file"},
		WorkspaceClaims: []string{"pkg/a/a.go"},
		Budget:          agentcoord.Budget{MaxModelRequests: 5},
	}
	out, runErr := runner.runCaptured(context.Background(), req, nil, nil)
	if out.SpoolPath != "" {
		defer os.Remove(out.SpoolPath)
	}
	if runErr != nil {
		t.Fatalf("runCaptured err = %v, want nil", runErr)
	}
	if hostRaw, _ := os.ReadFile(goFile); !strings.Contains(string(hostRaw), "done") {
		t.Fatalf("expected promoted host file to contain done, got: %s", string(hostRaw))
	}
}
