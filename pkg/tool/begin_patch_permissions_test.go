package tool

import (
	"slices"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/policy"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestExtractPatchTargetPaths_BeginPatch(t *testing.T) {
	patch := "*** Begin Patch\n*** Update File: source file\n*** Move to: dst\n@@\n-safe\n+new\n*** Add File: a/note\n+file\n*** Delete File: b/other\n*** End Patch"
	got := extractPatchTargetPaths(map[string]any{"patch": patch, "strip": 1})
	want := []string{"source file", "dst", "a/note", "b/other"}
	if !slices.Equal(got, want) {
		t.Fatalf("targets=%q, want %q", got, want)
	}
	if got := derivePatchTarget(patch); got != want[0] {
		t.Fatalf("primary target=%q", got)
	}
}
func TestNewPermissionMiddleware_MultifileEdits(t *testing.T) {
	exec := NewPermissionMiddleware(&PermissionGate{WorkspaceRoot: t.TempDir()})(func(*ExecutionContext) (*builtin.Result, error) {
		t.Fatal("denied path was passed to execution")
		return nil, nil
	})
	for _, ctx := range []*ExecutionContext{
		{ToolName: "apply_patch", Params: map[string]any{"patch": "*** Begin Patch\n*** Update File: allowed\n*** Move to: sub/.env\n*** End Patch"}},
		{ToolName: "language_server", Params: map[string]any{"path": "main.go", "action": "rename", "apply": true, "files": []any{"main.go", "sub/.env"}}},
		{ToolName: "structural_edit", Params: map[string]any{"path": "sub/.env", "apply": true}},
	} {
		if result, denied := (&Registry{}).checkBuiltinPermissionDefaults(ctx); !denied || !strings.Contains(result.Error, "sub/.env") {
			t.Fatalf("built-in defaults missed %s: %+v", ctx.ToolName, result)
		}
		result, err := exec(ctx)
		if err != nil || result.Success || !strings.Contains(result.Error, "sub/.env") {
			t.Fatalf("%s permission: %+v, %v", ctx.ToolName, result, err)
		}
	}
}

func TestDerivePermissionRequests_EditorTools(t *testing.T) {
	for _, tt := range []struct {
		tool       string
		params     map[string]any
		categories []string
	}{
		{"debug", map[string]any{"action": "launch", "path": "."}, []string{"shell", "file_read"}},
		{"debug", map[string]any{"action": "continue"}, []string{"shell"}},
		{"language_server", map[string]any{"action": "definition", "path": "src.go"}, []string{"shell", "file_read"}},
		{"language_server", map[string]any{"action": "rename", "path": "src.go", "files": []string{"src.go", "dst.go"}, "apply": true}, []string{"shell", "file_write", "file_write"}},
		{"read_resource", map[string]any{"uri": "PR://a/b/42"}, []string{string(policy.CategoryNetwork)}},
		{"read_resource", map[string]any{"uri": "hypha://a/b/object/item"}, []string{string(policy.CategoryNetwork)}},
		{"read_resource", map[string]any{"uri": "agent://worker/answer"}, []string{"file_read"}},
		{"web_search", map[string]any{"query": "hello"}, []string{string(policy.CategoryNetwork)}},
	} {
		var categories []string
		for _, req := range derivePermissionRequests(tt.tool, tt.params, t.TempDir(), "interactive") {
			categories = append(categories, req.Category)
		}
		if !slices.Equal(tt.categories, categories) {
			t.Errorf("%s categories %v, want %v", tt.tool, categories, tt.categories)
		}
	}
}
