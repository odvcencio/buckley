package builtin

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestExperimentToolNameAndSchema(t *testing.T) {
	tool := &ExperimentTool{}
	if got := tool.Name(); got != "experiment" {
		t.Fatalf("Name() = %q, want %q", got, "experiment")
	}
	if !strings.Contains(tool.Description(), "buckley experiment") {
		t.Errorf("Description() = %q, want mention of buckley experiment", tool.Description())
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Errorf("required = %v, want [action]", schema.Required)
	}
	wantEnum := []string{"list", "show", "compare", "diff", "profile", "run"}
	if got := schema.Properties["action"].Enum; !reflect.DeepEqual(got, wantEnum) {
		t.Errorf("action enum = %v, want %v", got, wantEnum)
	}
	for _, key := range []string{"id", "snapshot", "name", "prompt", "models", "criteria", "status", "limit", "format", "class", "timeout", "max_concurrent"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("schema missing property %q", key)
		}
	}
}

func TestExperimentToolBuildArgsValid(t *testing.T) {
	workDir := t.TempDir()
	snap := filepath.Join(workDir, "snap.json")
	tests := []struct {
		name     string
		params   map[string]any
		want     []string
		wantJSON bool
	}{
		{
			name:   "list bare",
			params: map[string]any{"action": "list"},
			want:   []string{"experiment", "list"},
		},
		{
			name:   "list filters",
			params: map[string]any{"action": "list", "status": "COMPLETED", "limit": float64(5)},
			want:   []string{"experiment", "list", "--status=completed", "--limit=5"},
		},
		{
			name:     "show json",
			params:   map[string]any{"action": "show", "id": "exp-1", "format": "json"},
			want:     []string{"experiment", "show", "exp-1", "--format=json"},
			wantJSON: true,
		},
		{
			name:     "compare snapshot",
			params:   map[string]any{"action": "compare", "snapshot": "snap.json"},
			want:     []string{"experiment", "compare", "--snapshot=" + snap},
			wantJSON: true,
		},
		{
			name:     "compare id alias",
			params:   map[string]any{"action": "compare", "id": "snap.json"},
			want:     []string{"experiment", "compare", "--snapshot=" + snap},
			wantJSON: true,
		},
		{
			name:   "diff output",
			params: map[string]any{"action": "diff", "id": "exp-2", "show_output": true, "max_output": 100},
			want:   []string{"experiment", "diff", "exp-2", "--output", "--max-output=100"},
		},
		{
			name:     "profile all flags",
			params:   map[string]any{"action": "profile", "id": "exp-3", "version": "v1", "class": "frontier", "dry_run": true, "json": true},
			want:     []string{"experiment", "profile", "exp-3", "--version=v1", "--class=frontier", "--dry-run", "--json"},
			wantJSON: true,
		},
		{
			name: "run full",
			params: map[string]any{
				"action": "run", "name": "trial1", "prompt": "Fix it - now",
				"models": []any{"gpt-x", "claude-y"}, "model": "extra-z",
				"criteria": []string{"test_pass:go test ./..."},
				"timeout":  "90s", "max_concurrent": 2,
			},
			want: []string{"experiment", "run", "trial1", "--prompt=Fix it - now", "--model=gpt-x", "--model=claude-y", "--model=extra-z", "--criteria=test_pass:go test ./...", "--timeout=1m30s", "--max-concurrent=2"},
		},
		{
			name:   "run string models coerced",
			params: map[string]any{"action": "run", "name": "n", "prompt": "p", "models": "m1"},
			want:   []string{"experiment", "run", "n", "--prompt=p", "--model=m1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, parseJSON, err := buildExperimentArgs(tc.params, workDir)
			if err != nil {
				t.Fatalf("buildExperimentArgs error: %v", err)
			}
			if !reflect.DeepEqual(args, tc.want) {
				t.Errorf("args = %v, want %v", args, tc.want)
			}
			if parseJSON != tc.wantJSON {
				t.Errorf("parseJSON = %v, want %v", parseJSON, tc.wantJSON)
			}
		})
	}
}

func TestExperimentToolBuildArgsInvalid(t *testing.T) {
	workDir := t.TempDir()
	tests := []struct {
		name   string
		params map[string]any
	}{
		{"missing action", map[string]any{}},
		{"bad action", map[string]any{"action": "delete"}},
		{"show no id", map[string]any{"action": "show"}},
		{"show dash id", map[string]any{"action": "show", "id": "-evil"}},
		{"show bad format", map[string]any{"action": "show", "id": "x", "format": "yaml"}},
		{"diff no id", map[string]any{"action": "diff"}},
		{"diff negative max_output", map[string]any{"action": "diff", "id": "x", "max_output": -1}},
		{"diff bool type", map[string]any{"action": "diff", "id": "x", "show_output": "yes"}},
		{"compare no snapshot", map[string]any{"action": "compare"}},
		{"compare traversal", map[string]any{"action": "compare", "snapshot": "../outside.json"}},
		{"compare absolute outside", map[string]any{"action": "compare", "snapshot": filepath.Join(filepath.Dir(workDir), "outside.json")}},
		{"profile no id", map[string]any{"action": "profile"}},
		{"profile bad class", map[string]any{"action": "profile", "id": "x", "class": "mega"}},
		{"list bad status", map[string]any{"action": "list", "status": "done"}},
		{"list zero limit", map[string]any{"action": "list", "limit": 0}},
		{"list fractional limit", map[string]any{"action": "list", "limit": 1.5}},
		{"run no name", map[string]any{"action": "run", "prompt": "p", "models": []any{"m"}}},
		{"run dash name", map[string]any{"action": "run", "name": "-x", "prompt": "p", "models": []any{"m"}}},
		{"run no prompt", map[string]any{"action": "run", "name": "n", "models": []any{"m"}}},
		{"run no models", map[string]any{"action": "run", "name": "n", "prompt": "p"}},
		{"run blank models", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{" "}}},
		{"run bad model type", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{42}}},
		{"run bad criteria no colon", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{"m"}, "criteria": []any{"test_pass"}}},
		{"run bad criteria type", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{"m"}, "criteria": []any{"frobnicate:x"}}},
		{"run bad timeout", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{"m"}, "timeout": "soon"}},
		{"run zero timeout", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{"m"}, "timeout": "0s"}},
		{"run zero max_concurrent", map[string]any{"action": "run", "name": "n", "prompt": "p", "models": []any{"m"}, "max_concurrent": 0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, _, err := buildExperimentArgs(tc.params, workDir)
			if err == nil {
				t.Fatalf("buildExperimentArgs(%v) = %v, want error", tc.params, args)
			}
		})
	}
}

func TestExperimentToolExecuteValidationError(t *testing.T) {
	tool := &ExperimentTool{}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{"action": "show"})
	if err != nil {
		t.Fatalf("Execute error = %v, want nil (failure in Result)", err)
	}
	if result == nil || result.Success {
		t.Fatalf("result = %+v, want failed result", result)
	}
	if !strings.Contains(result.Error, "id is required") {
		t.Errorf("Error = %q, want id required", result.Error)
	}
}

// Fake buckley binary records argv (one per line) and emits JSON for compare.
func writeFakeBuckley(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake shell script requires unix")
	}
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv.txt")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\" >> " + argvFile + "; done\n" +
		"case \"$*\" in *compare*) printf '{\"ok\":true}\\n';; *) echo \"fake buckley output\";; esac\n"
	path := filepath.Join(dir, "buckley")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake buckley: %v", err)
	}
	return path
}

func TestExperimentToolExecuteList(t *testing.T) {
	tool := &ExperimentTool{Executable: writeFakeBuckley(t)}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{"action": "list", "status": "failed", "limit": 3})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	args, _ := result.Data["args"].([]string)
	want := []string{"experiment", "list", "--status=failed", "--limit=3"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
	if stdout, _ := result.Data["stdout"].(string); !strings.Contains(stdout, "fake buckley output") {
		t.Errorf("stdout = %q, want fake output", stdout)
	}
}

func TestExperimentToolExecuteCompareParsesJSON(t *testing.T) {
	workDir := t.TempDir()
	tool := &ExperimentTool{Executable: writeFakeBuckley(t)}
	tool.SetWorkDir(workDir)
	result, err := tool.Execute(map[string]any{"action": "compare", "snapshot": "snap.json"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	parsed, ok := result.Data["json"].(map[string]any)
	if !ok || parsed["ok"] != true {
		t.Errorf("data[json] = %v (%T), want decoded ok object", result.Data["json"], result.Data["json"])
	}
	args, _ := result.Data["args"].([]string)
	wantSnap := "--snapshot=" + filepath.Join(workDir, "snap.json")
	if len(args) != 3 || args[0] != "experiment" || args[1] != "compare" {
		t.Errorf("args = %v, want experiment compare ...", args)
	} else if len(args) > 2 && args[2] != wantSnap {
		t.Errorf("snapshot arg = %q, want %q", args[2], wantSnap)
	}
}

func TestExperimentToolExecuteRunArgv(t *testing.T) {
	tool := &ExperimentTool{Executable: writeFakeBuckley(t)}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{
		"action": "run", "name": "trial", "prompt": "do thing",
		"models": []any{"m1", "m2"}, "criteria": []any{"contains:done"},
	})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	args, _ := result.Data["args"].([]string)
	want := []string{"experiment", "run", "trial", "--prompt=do thing", "--model=m1", "--model=m2", "--criteria=contains:done"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
}
