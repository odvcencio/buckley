package builtin

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGoalToolNameAndSchema(t *testing.T) {
	tool := &GoalTool{}
	if got := tool.Name(); got != "goal" {
		t.Fatalf("Name() = %q, want %q", got, "goal")
	}
	if !strings.Contains(tool.Description(), "buckley goal") {
		t.Errorf("Description() = %q, want mention of buckley goal", tool.Description())
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Errorf("required = %v, want [action]", schema.Required)
	}
	wantEnum := []string{"list", "status", "report", "audit", "preflight", "start"}
	if got := schema.Properties["action"].Enum; !reflect.DeepEqual(got, wantEnum) {
		t.Errorf("action enum = %v, want %v", got, wantEnum)
	}
	for _, key := range []string{"run_id", "goal", "dir", "json", "launch_profile"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("schema missing property %q", key)
		}
	}
}

func TestBuckleyOpsToolNameAndSchema(t *testing.T) {
	tool := &BuckleyOpsTool{}
	if got := tool.Name(); got != "buckley_ops" {
		t.Fatalf("Name() = %q, want %q", got, "buckley_ops")
	}
	schema := tool.Parameters()
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Errorf("required = %v, want [action]", schema.Required)
	}
	wantEnum := []string{"doctor", "models", "sessions", "hunt", "dream"}
	if got := schema.Properties["action"].Enum; !reflect.DeepEqual(got, wantEnum) {
		t.Errorf("action enum = %v, want %v", got, wantEnum)
	}
	for _, key := range []string{"dir", "json", "limit", "min_severity", "ideas", "plan", "dry_run"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("schema missing property %q", key)
		}
	}
}

func TestGoalToolBuildArgsValid(t *testing.T) {
	workDir := t.TempDir()
	subdir := filepath.Join(workDir, "sub")
	tests := []struct {
		name     string
		params   map[string]any
		want     []string
		wantJSON bool
		wantDir  string
	}{
		{"list bare", map[string]any{"action": "list"}, []string{"goal", "list"}, false, workDir},
		{"list json parse", map[string]any{"action": "list", "json": true}, []string{"goal", "list"}, true, workDir},
		{"status", map[string]any{"action": "status", "run_id": "run-1"}, []string{"goal", "status", "run-1"}, false, workDir},
		{"report json", map[string]any{"action": "report", "run_id": "r2", "json": true}, []string{"goal", "report", "r2"}, true, workDir},
		{"audit", map[string]any{"action": "audit", "run_id": "r3"}, []string{"goal", "audit", "r3"}, false, workDir},
		{"preflight", map[string]any{"action": "preflight", "launch_profile": "gsxmail"}, []string{"goal", "preflight", "--launch-profile=gsxmail"}, false, workDir},
		{"preflight json dir", map[string]any{"action": "preflight", "launch_profile": "gosx", "json": true, "dir": "sub"}, []string{"goal", "preflight", "--launch-profile=gosx", "--workspace=" + subdir, "--json"}, true, subdir},
		{"start", map[string]any{"action": "start", "goal": "ship it - now"}, []string{"goal", "start", "ship it - now"}, false, workDir},
		{"status dir", map[string]any{"action": "status", "run_id": "r1", "dir": "sub"}, []string{"goal", "status", "r1"}, false, subdir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, parseJSON, runDir, err := buildGoalArgs(tc.params, workDir)
			if err != nil {
				t.Fatalf("buildGoalArgs error: %v", err)
			}
			if !reflect.DeepEqual(args, tc.want) {
				t.Errorf("args = %v, want %v", args, tc.want)
			}
			if parseJSON != tc.wantJSON {
				t.Errorf("parseJSON = %v, want %v", parseJSON, tc.wantJSON)
			}
			if runDir != tc.wantDir {
				t.Errorf("runDir = %q, want %q", runDir, tc.wantDir)
			}
		})
	}
}

func TestGoalToolBuildArgsInvalid(t *testing.T) {
	workDir := t.TempDir()
	tests := []struct {
		name   string
		params map[string]any
	}{
		{"missing action", map[string]any{}},
		{"bad action", map[string]any{"action": "delete"}},
		{"status no run_id", map[string]any{"action": "status"}},
		{"report dash run_id", map[string]any{"action": "report", "run_id": "-x"}},
		{"audit no run_id", map[string]any{"action": "audit"}},
		{"start no goal", map[string]any{"action": "start"}},
		{"start dash goal", map[string]any{"action": "start", "goal": "-evil"}},
		{"preflight no profile", map[string]any{"action": "preflight"}},
		{"preflight bad profile", map[string]any{"action": "preflight", "launch_profile": "nope"}},
		{"traversal dir", map[string]any{"action": "list", "dir": "../outside"}},
		{"json wrong type", map[string]any{"action": "list", "json": "yes"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, _, _, err := buildGoalArgs(tc.params, workDir)
			if err == nil {
				t.Fatalf("buildGoalArgs(%v) = %v, want error", tc.params, args)
			}
		})
	}
}

func TestBuckleyOpsToolBuildArgsValid(t *testing.T) {
	workDir := t.TempDir()
	subdir := filepath.Join(workDir, "sub")
	tests := []struct {
		name     string
		params   map[string]any
		want     []string
		wantJSON bool
		wantDir  string
	}{
		{"doctor", map[string]any{"action": "doctor"}, []string{"doctor", "check"}, false, workDir},
		{"models", map[string]any{"action": "models"}, []string{"models", "refresh"}, false, workDir},
		{"models dry_run", map[string]any{"action": "models", "dry_run": true}, []string{"models", "refresh", "--dry-run"}, false, workDir},
		{"sessions", map[string]any{"action": "sessions"}, []string{"session", "list"}, false, workDir},
		{"sessions json", map[string]any{"action": "sessions", "json": true}, []string{"session", "list"}, true, workDir},
		{"hunt bare", map[string]any{"action": "hunt"}, []string{"hunt"}, false, workDir},
		{"hunt full", map[string]any{"action": "hunt", "dir": "sub", "limit": float64(5), "min_severity": 3}, []string{"hunt", "--dir=" + subdir, "--limit=5", "--min-severity=3"}, false, subdir},
		{"dream bare", map[string]any{"action": "dream"}, []string{"dream"}, false, workDir},
		{"dream full", map[string]any{"action": "dream", "ideas": true, "plan": true}, []string{"dream", "--ideas", "--plan"}, false, workDir},
		{"doctor dir workdir", map[string]any{"action": "doctor", "dir": "sub"}, []string{"doctor", "check"}, false, subdir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, parseJSON, runDir, err := buildBuckleyOpsArgs(tc.params, workDir)
			if err != nil {
				t.Fatalf("buildBuckleyOpsArgs error: %v", err)
			}
			if !reflect.DeepEqual(args, tc.want) {
				t.Errorf("args = %v, want %v", args, tc.want)
			}
			if parseJSON != tc.wantJSON {
				t.Errorf("parseJSON = %v, want %v", parseJSON, tc.wantJSON)
			}
			if runDir != tc.wantDir {
				t.Errorf("runDir = %q, want %q", runDir, tc.wantDir)
			}
		})
	}
}

func TestBuckleyOpsToolBuildArgsInvalid(t *testing.T) {
	workDir := t.TempDir()
	tests := []struct {
		name   string
		params map[string]any
	}{
		{"missing action", map[string]any{}},
		{"bad action", map[string]any{"action": "restart"}},
		{"hunt zero limit", map[string]any{"action": "hunt", "limit": 0}},
		{"hunt fractional limit", map[string]any{"action": "hunt", "limit": 1.5}},
		{"hunt severity low", map[string]any{"action": "hunt", "min_severity": 0}},
		{"hunt severity high", map[string]any{"action": "hunt", "min_severity": 11}},
		{"hunt traversal", map[string]any{"action": "hunt", "dir": "../outside"}},
		{"dream ideas type", map[string]any{"action": "dream", "ideas": "yes"}},
		{"models dry_run type", map[string]any{"action": "models", "dry_run": "yes"}},
		{"json wrong type", map[string]any{"action": "doctor", "json": "yes"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, _, _, err := buildBuckleyOpsArgs(tc.params, workDir)
			if err == nil {
				t.Fatalf("buildBuckleyOpsArgs(%v) = %v, want error", tc.params, args)
			}
		})
	}
}

func TestGoalToolExecuteValidationError(t *testing.T) {
	tool := &GoalTool{}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{"action": "status"})
	if err != nil {
		t.Fatalf("Execute error = %v, want nil (failure in Result)", err)
	}
	if result == nil || result.Success {
		t.Fatalf("result = %+v, want failed result", result)
	}
	if !strings.Contains(result.Error, "run_id is required") {
		t.Errorf("Error = %q, want run_id required", result.Error)
	}
}

func TestBuckleyOpsToolExecuteValidationError(t *testing.T) {
	tool := &BuckleyOpsTool{}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{"action": "hunt", "min_severity": 99})
	if err != nil {
		t.Fatalf("Execute error = %v, want nil (failure in Result)", err)
	}
	if result == nil || result.Success {
		t.Fatalf("result = %+v, want failed result", result)
	}
	if !strings.Contains(result.Error, "min_severity") {
		t.Errorf("Error = %q, want min_severity range error", result.Error)
	}
}

func TestGoalToolExecuteWithFakeBinary(t *testing.T) {
	tool := &GoalTool{Executable: writeFakeBuckley(t)}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{"action": "status", "run_id": "run-9"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	args, _ := result.Data["args"].([]string)
	want := []string{"goal", "status", "run-9"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
	if stdout, _ := result.Data["stdout"].(string); !strings.Contains(stdout, "fake buckley output") {
		t.Errorf("stdout = %q, want fake output", stdout)
	}
}

func TestBuckleyOpsToolExecuteWithFakeBinary(t *testing.T) {
	tool := &BuckleyOpsTool{Executable: writeFakeBuckley(t)}
	workDir := t.TempDir()
	tool.SetWorkDir(workDir)
	result, err := tool.Execute(map[string]any{"action": "hunt", "limit": 2, "min_severity": 4})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	args, _ := result.Data["args"].([]string)
	want := []string{"hunt", "--limit=2", "--min-severity=4"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
}
