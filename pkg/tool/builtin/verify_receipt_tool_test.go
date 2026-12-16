package builtin

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestVerifyReceiptTool_NameAndSchema(t *testing.T) {
	tool := &VerifyReceiptTool{}
	if got := tool.Name(); got != "verify_receipt" {
		t.Fatalf("Name() = %q, want verify_receipt", got)
	}
	if strings.TrimSpace(tool.Description()) == "" {
		t.Error("Description() is empty")
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	for _, key := range []string{"action", "command", "label", "paths", "dir", "limit", "json"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("schema missing property %q", key)
		}
	}
	if got := schema.Properties["action"].Enum; !reflect.DeepEqual(got, []string{"list", "record", "run"}) {
		t.Errorf("action enum = %v, want [list record run]", got)
	}
	if !reflect.DeepEqual(schema.Required, []string{"action"}) {
		t.Errorf("Required = %v, want [action]", schema.Required)
	}
	if schema.Properties["command"].Type != "array" || schema.Properties["paths"].Type != "array" {
		t.Error("command and paths should be arrays")
	}
	if schema.Properties["limit"].Type != "integer" || schema.Properties["json"].Type != "boolean" {
		t.Error("limit should be integer and json boolean")
	}
}

func TestVerifyReceiptTool_BuildArgs(t *testing.T) {
	workDir := t.TempDir()
	tool := &VerifyReceiptTool{}
	tool.SetWorkDir(workDir)

	tests := []struct {
		name   string
		params map[string]any
		want   []string
	}{
		{
			name:   "list default",
			params: map[string]any{"action": "list"},
			want:   []string{"verify", "list"},
		},
		{
			name:   "list with dir",
			params: map[string]any{"action": "list", "dir": "sub"},
			want:   []string{"verify", "list", "--dir=" + filepath.Join(workDir, "sub")},
		},
		{
			name:   "run with label and paths",
			params: map[string]any{"action": "run", "label": "unit", "paths": []any{"pkg/**", "cmd/**"}},
			want:   []string{"verify", "run", "--name=unit", "--paths=pkg/**", "--paths=cmd/**"},
		},
		{
			name:   "run name alias",
			params: map[string]any{"action": "run", "name": "unit"},
			want:   []string{"verify", "run", "--name=unit"},
		},
		{
			name:   "record argv after separator",
			params: map[string]any{"action": "record", "label": "unit", "paths": []string{"pkg/**"}, "command": []any{"go", "test", "./pkg/...", "-run=TestX"}},
			want:   []string{"verify", "record", "--paths=pkg/**", "--name=unit", "--", "go", "test", "./pkg/...", "-run=TestX"},
		},
		{
			name:   "record string command split",
			params: map[string]any{"action": "record", "paths": "pkg/**", "command": "go test ./pkg/..."},
			want:   []string{"verify", "record", "--paths=pkg/**", "--", "go", "test", "./pkg/..."},
		},
		{
			name:   "record dash-leading command preserved",
			params: map[string]any{"action": "RECORD", "command": []string{"-weird", "x"}},
			want:   []string{"verify", "record", "--", "-weird", "x"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := tool.parseParams(tc.params)
			if err != nil {
				t.Fatalf("parseParams: %v", err)
			}
			got, err := buildVerifyReceiptArgs(req)
			if err != nil {
				t.Fatalf("buildVerifyReceiptArgs: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("args = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVerifyReceiptTool_RejectsInvalidParams(t *testing.T) {
	tool := &VerifyReceiptTool{}
	tool.SetWorkDir(t.TempDir())

	tests := []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"missing action", map[string]any{}, "action"},
		{"unknown action", map[string]any{"action": "bogus"}, "action"},
		{"record without command", map[string]any{"action": "record", "paths": []string{"pkg/**"}}, "command"},
		{"run with command", map[string]any{"action": "run", "command": []string{"go", "test"}}, "command"},
		{"list with paths", map[string]any{"action": "list", "paths": []string{"pkg/**"}}, "paths"},
		{"list with label", map[string]any{"action": "list", "label": "x"}, "label"},
		{"list with command", map[string]any{"action": "list", "command": []string{"go"}}, "command"},
		{"negative limit", map[string]any{"action": "list", "limit": -1}, "limit"},
		{"dir escape", map[string]any{"action": "list", "dir": "../outside"}, "dir"},
		{"command wrong type", map[string]any{"action": "record", "command": 42}, "command"},
		{"command non-string element", map[string]any{"action": "record", "command": []any{"go", 1}}, "command"},
		{"command empty element", map[string]any{"action": "record", "command": []string{"go", " "}}, "command"},
		{"paths empty element", map[string]any{"action": "run", "paths": []string{""}}, "paths"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tool.Execute(tc.params)
			if err != nil {
				t.Fatalf("Execute error = %v, want nil with failed Result", err)
			}
			if result.Success {
				t.Fatalf("result succeeded, want failure: %+v", result)
			}
			if !strings.Contains(result.Error, tc.want) {
				t.Errorf("Error = %q, want containing %q", result.Error, tc.want)
			}
		})
	}
}

func TestVerifyReceiptTool_ParseLimitAndJSON(t *testing.T) {
	tool := &VerifyReceiptTool{}
	tool.SetWorkDir(t.TempDir())
	req, err := tool.parseParams(map[string]any{"action": "list", "limit": 123, "json": true})
	if err != nil {
		t.Fatalf("parseParams: %v", err)
	}
	if req.limit != 123 || !req.jsonOut {
		t.Errorf("limit/json = %d/%v, want 123/true", req.limit, req.jsonOut)
	}
	// JSON numbers arrive as float64 from model params.
	req, err = tool.parseParams(map[string]any{"action": "run", "limit": float64(7)})
	if err != nil {
		t.Fatalf("parseParams numeric limit: %v", err)
	}
	if req.limit != 7 {
		t.Errorf("limit = %d, want 7", req.limit)
	}
}

// writeVerifyReceiptFakeCLI creates a script standing in for `buckley` that
// echoes its argv (one per line) plus a marker line, and can emit JSON or
// fail depending on FAKE_VERIFY_MODE.
func writeVerifyReceiptFakeCLI(t *testing.T) string {
	t.Helper()
	script := "#!/bin/sh\n" +
		"if [ \"$FAKE_VERIFY_MODE\" = json ]; then printf '{\"ok\":true}\\n'; exit 0; fi\n" +
		"printf 'arg:%s\\n' \"$@\"\n" +
		"if [ \"$FAKE_VERIFY_MODE\" = json ]; then printf '{\"ok\":true}\\n'; fi\n" +
		"if [ \"$FAKE_VERIFY_MODE\" = fail ]; then echo fake-boom >&2; exit 3; fi\n"
	path := filepath.Join(t.TempDir(), "fake-buckley")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}
	return path
}

func TestVerifyReceiptTool_ExecuteDispatchesRecord(t *testing.T) {
	tool := &VerifyReceiptTool{Executable: writeVerifyReceiptFakeCLI(t)}
	tool.SetWorkDir(t.TempDir())
	result, err := tool.Execute(map[string]any{
		"action":  "record",
		"label":   "unit",
		"paths":   []any{"pkg/**"},
		"command": []any{"go", "test", "./pkg/..."},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	if result.Data["action"] != "record" {
		t.Errorf("data action = %v, want record", result.Data["action"])
	}
	args, _ := result.Data["args"].([]string)
	want := []string{"verify", "record", "--paths=pkg/**", "--name=unit", "--", "go", "test", "./pkg/..."}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("data args = %v, want %v", args, want)
	}
	stdout, _ := result.Data["stdout"].(string)
	for _, frag := range []string{"arg:verify", "arg:record", "arg:--", "arg:go"} {
		if !strings.Contains(stdout, frag) {
			t.Errorf("stdout %q missing %q", stdout, frag)
		}
	}
}

func TestVerifyReceiptTool_ExecuteJSONAndFailure(t *testing.T) {
	fake := writeVerifyReceiptFakeCLI(t)

	tool := &VerifyReceiptTool{Executable: fake}
	tool.SetWorkDir(t.TempDir())
	tool.SetEnv(map[string]string{"FAKE_VERIFY_MODE": "json"})
	result, err := tool.Execute(map[string]any{"action": "list", "json": true})
	if err != nil {
		t.Fatalf("Execute json: %v", err)
	}
	if !result.Success {
		t.Fatalf("json result failed: %s", result.Error)
	}
	parsed, ok := result.Data["json"].(map[string]any)
	if !ok || parsed["ok"] != true {
		t.Errorf("data json = %v, want decoded {ok:true}", result.Data["json"])
	}

	tool.SetEnv(map[string]string{"FAKE_VERIFY_MODE": "fail"})
	result, err = tool.Execute(map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("Execute fail: %v (want nil error, failure in Result)", err)
	}
	if result.Success {
		t.Fatalf("result succeeded, want failure: %+v", result)
	}
	if result.Data["exit_code"] != 3 || !strings.Contains(result.Error, "fake-boom") {
		t.Errorf("failure result = %+v, want exit 3 and stderr preview", result)
	}
	if result.Data["action"] != "list" {
		t.Errorf("data action = %v, want list", result.Data["action"])
	}
}

func TestVerifyReceiptTool_NilReceiver(t *testing.T) {
	var tool *VerifyReceiptTool
	result, err := tool.Execute(map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("nil Execute error = %v", err)
	}
	if result.Success || result.Error == "" {
		t.Fatalf("nil result = %+v, want failed with message", result)
	}
}
