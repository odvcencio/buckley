package tool

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/policy"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestDerivePermissionRequestsMalformedInputsFailClosed(t *testing.T) {
	tests := []struct {
		name, tool, arg, category string
		params map[string]any
	}{
		{name: "resource", tool: "read_resource", arg: "not-a-uri", category: string(policy.CategoryNetwork), params: map[string]any{"uri": "not-a-uri"}},
		{name: "code", tool: "run_code", arg: "<nil> <nil>", category: "shell", params: map[string]any{}},
		{name: "patch", tool: "apply_patch", arg: "<unparsed-patch>", category: string(policy.CategoryFileWrite), params: map[string]any{"patch": "malformed patch content"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reqs := derivePermissionRequests(tt.tool, tt.params, t.TempDir(), policy.PostureUnattended)
			if len(reqs) != 1 || reqs[0].Arg != tt.arg || reqs[0].Category != tt.category || reqs[0].WorkspaceRelative {
				t.Fatalf("unexpected fail-closed request: %+v", reqs)
			}
		})
	}
}

func TestPermissionMiddlewareMalformedInputsDeniedOrParked(t *testing.T) {
	tests := []struct {
		name, tool string
		params map[string]any
		layer policy.PermissionLayer
		want string
	}{
		{name: "resource denied", tool: "read_resource", params: map[string]any{"uri": "not-a-uri"}, layer: policy.PermissionLayer{Name: "strict", Rules: []policy.PermissionRule{{Tool: "read_resource", Action: policy.PermissionDeny}}}, want: "permission denied"},
		{name: "code parked", tool: "run_code", params: map[string]any{}, layer: policy.PermissionLayer{Name: "strict", Rules: []policy.PermissionRule{{Tool: "run_code", Action: policy.PermissionAsk}}}, want: "parked"},
		{name: "patch denied", tool: "apply_patch", params: map[string]any{"patch": "malformed patch content"}, layer: policy.PermissionLayer{Name: "strict", Rules: []policy.PermissionRule{{Tool: "apply_patch", Action: policy.PermissionDeny}}}, want: "permission denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			gate := &PermissionGate{Layers: []policy.PermissionLayer{tt.layer}, Posture: policy.PostureUnattended, ParkAskDecisions: true}
			exec := NewPermissionMiddleware(gate)(func(*ExecutionContext) (*builtin.Result, error) {
				called = true
				return &builtin.Result{Success: true}, nil
			})
			result, err := exec(&ExecutionContext{ToolName: tt.tool, Params: tt.params})
			if err != nil || called || result == nil || result.Success || !strings.Contains(result.Error, tt.want) {
				t.Fatalf("expected governed %q result, called=%v result=%#v err=%v", tt.want, called, result, err)
			}
		})
	}
}
