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

func TestSwarmInProc_CellIsolationRunsVerifyAndPromotes(t *testing.T) {
	resetDelegationGuardForTest()
	workDir := t.TempDir()
	initTestGoModule(t, workDir)

	if err := os.WriteFile(filepath.Join(workDir, "pkg/a/a_test.go"), []byte(
		"package a\n\nimport \"testing\"\n\nfunc TestAlpha(t *testing.T) {\n\tif got := Alpha(); got != \"cell-ok\" {\n\t\tt.Fatalf(\"got %q, want cell-ok\", got)\n\t}\n}\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	sess, err := overlay.PrepareCellSessionWithSeed(workDir, []string{"pkg/a/a.go"}, nil)
	if err != nil {
		t.Fatalf("PrepareCellSessionWithSeed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	if sess.Backend() != overlay.BackendCells {
		t.Fatalf("sess.Backend() = %q, want %q", sess.Backend(), overlay.BackendCells)
	}

	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{
				onCall: func(_ context.Context, callIdx int, _ model.ChatRequest) (*model.ChatResponse, error) {
					switch callIdx {
					case 0:
						return inProcToolCallResponse("c1", "edit_decl", map[string]any{
							"path":        "pkg/a/a.go",
							"symbol":      "Alpha",
							"replacement": "func Alpha() string {\n\treturn \"cell-ok\"\n}",
						}, "tool_calls", 40, 20), nil
					case 1:
						return inProcToolCallResponse("c2", "run_verification", map[string]any{
							"command": "go test ./pkg/a",
						}, "tool_calls", 50, 20), nil
					default:
						return inProcFinalResponse("verified inside cell sandbox", 30, 10), nil
					}
				},
			}
		},
	}

	req := subagent.Request{
		ID:              "run-cell-1",
		ParentSessionID: "sess-cell-1",
		Model:           "mock/cell-worker",
		Isolation:       overlay.ModeCell,
		Task:            "Update Alpha to cell-ok and verify",
		AllowedTools:    []string{"edit_decl", "run_verification"},
		WorkspaceClaims: []string{"pkg/a/a.go"},
		Budget:          agentcoord.Budget{MaxModelRequests: 5},
	}

	out, err := runner.runInProcess(context.Background(), req, subagent.ChildContractFromRequest(req), workDir, sess, nil, nil, nil, nil, nil, nil)
	if out.SpoolPath != "" {
		_ = os.Remove(out.SpoolPath)
	}
	if err != nil {
		t.Fatalf("runInProcess cell err: %v", err)
	}

	// Host must still be untouched before promotion.
	if hostRaw, _ := os.ReadFile(filepath.Join(workDir, "pkg/a/a.go")); strings.Contains(string(hostRaw), "cell-ok") {
		t.Fatalf("host a.go mutated before promotion: %q", string(hostRaw))
	}

	rec, err := overlay.NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := rec.PromoteSingle(req.ID, sess)
	if err != nil {
		t.Fatalf("PromoteSingle: %v", err)
	}
	if len(receipt.PromotedFiles) != 1 || receipt.PromotedFiles[0] != "pkg/a/a.go" {
		t.Fatalf("PromotedFiles = %+v, want [pkg/a/a.go]", receipt.PromotedFiles)
	}
	if hostRaw, _ := os.ReadFile(filepath.Join(workDir, "pkg/a/a.go")); !strings.Contains(string(hostRaw), "cell-ok") {
		t.Fatalf("host a.go after promote = %q, want cell-ok", string(hostRaw))
	}
}
