package builtin

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// writeFakeBuckleyWorktreePR writes a tiny POSIX script echoing its argv, used as
// the Executable override so Execute can run end-to-end via runBuckleyCLI.
func writeFakeBuckleyWorktreePR(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake executable script requires a POSIX shell")
	}
	path := filepath.Join(t.TempDir(), "buckley-fake")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' \"fake-buckley\"\n"), 0o755); err != nil {
		t.Fatalf("write fake buckley: %v", err)
	}
	return path
}

func TestWorktreeToolNameAndSchema(t *testing.T) {
	tool := &WorktreeTool{}
	if got := tool.Name(); got != "worktree" {
		t.Fatalf("Name() = %q, want %q", got, "worktree")
	}
	if tool.Description() == "" {
		t.Fatal("Description() is empty")
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	if got, want := schema.Properties["action"].Enum, []string{"list", "create", "remove"}; !reflect.DeepEqual(got, want) {
		t.Errorf("action enum = %v, want %v", got, want)
	}
	for _, prop := range []string{"branch", "path", "container", "root"} {
		if _, ok := schema.Properties[prop]; !ok {
			t.Errorf("missing property %q", prop)
		}
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Errorf("required = %v, want [action]", schema.Required)
	}
}

func TestWorktreeToolBuildArgs(t *testing.T) {
	workDir := t.TempDir()
	join := func(elem ...string) string {
		parts := append([]string{workDir}, elem...)
		return filepath.Join(parts...)
	}
	tests := []struct {
		name    string
		params  map[string]any
		want    []string
		wantErr string
	}{
		{name: "list", params: map[string]any{"action": "list"}, want: []string{"worktree", "list"}},
		{name: "create by branch", params: map[string]any{"action": "create", "branch": "feat/x"}, want: []string{"worktree", "create", "feat/x"}},
		{name: "create container and root", params: map[string]any{"action": "create", "branch": "b1", "container": true, "root": "wt-root"}, want: []string{"worktree", "create", "--container", "--root=" + join("wt-root"), "b1"}},
		{name: "create by path", params: map[string]any{"action": "create", "path": "trees/b1"}, want: []string{"worktree", "create", join("trees", "b1")}},
		{name: "remove by branch", params: map[string]any{"action": "remove", "branch": "old"}, want: []string{"worktree", "remove", "old"}},
		{name: "remove by path", params: map[string]any{"action": "remove", "path": "trees/old"}, want: []string{"worktree", "remove", join("trees", "old")}},

		{name: "invalid action", params: map[string]any{"action": "bogus"}, wantErr: "action parameter must be one of"},
		{name: "missing action", params: map[string]any{}, wantErr: "action parameter must be one of"},
		{name: "create missing branch and path", params: map[string]any{"action": "create"}, wantErr: "branch parameter is required"},
		{name: "remove missing branch and path", params: map[string]any{"action": "remove"}, wantErr: "branch parameter is required"},
		{name: "flag-like branch", params: map[string]any{"action": "create", "branch": "--container"}, wantErr: "invalid branch"},
		{name: "branch with dotdot", params: map[string]any{"action": "create", "branch": "a..b"}, wantErr: "invalid branch"},
		{name: "branch with space", params: map[string]any{"action": "create", "branch": "a b"}, wantErr: "invalid branch"},
		{name: "path traversal", params: map[string]any{"action": "create", "path": filepath.Join("..", "outside")}, wantErr: "invalid path"},
		{name: "absolute path outside", params: map[string]any{"action": "create", "path": filepath.Join(filepath.Dir(workDir), "outside")}, wantErr: "invalid path"},
		{name: "list with branch", params: map[string]any{"action": "list", "branch": "b"}, wantErr: "branch parameter is only valid"},
		{name: "list with container", params: map[string]any{"action": "list", "container": true}, wantErr: "container parameter is only valid"},
		{name: "remove with root", params: map[string]any{"action": "remove", "branch": "b", "root": "r"}, wantErr: "root parameter is only valid"},
		{name: "remove with container", params: map[string]any{"action": "remove", "branch": "b", "container": true}, wantErr: "container parameter is only valid"},
		{name: "non-bool container", params: map[string]any{"action": "create", "branch": "b", "container": "yes"}, wantErr: "container parameter must be a boolean"},
		{name: "negative limit", params: map[string]any{"action": "list", "limit": -1}, wantErr: "limit parameter cannot be negative"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tool := &WorktreeTool{}
			tool.SetWorkDir(workDir)
			req, err := tool.parseParams(tc.params)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			args, err := buildWorktreeArgs(req)
			if err != nil {
				t.Fatalf("buildWorktreeArgs: %v", err)
			}
			if !reflect.DeepEqual(args, tc.want) {
				t.Fatalf("args = %#v, want %#v", args, tc.want)
			}
		})
	}
}

func TestWorktreeToolExecuteValidationSkipsRunner(t *testing.T) {
	tool := &WorktreeTool{Executable: filepath.Join(t.TempDir(), "does-not-exist")}
	tool.SetWorkDir(t.TempDir())
	res, err := tool.Execute(map[string]any{"action": "create"})
	if err != nil {
		t.Fatalf("Execute error = %v, want nil", err)
	}
	if res == nil || res.Success || !strings.Contains(res.Error, "branch parameter is required") {
		t.Fatalf("result = %+v, want validation failure", res)
	}
}

func TestWorktreeToolExecuteRunsCLI(t *testing.T) {
	tool := &WorktreeTool{Executable: writeFakeBuckleyWorktreePR(t)}
	tool.SetWorkDir(t.TempDir())
	res, err := tool.Execute(map[string]any{"action": "create", "branch": "feat/x"})
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("result = %+v, want success", res)
	}
	want := []string{"worktree", "create", "feat/x"}
	if got := res.Data["args"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("data args = %v, want %v", got, want)
	}
	if got := res.Data["action"]; got != "create" {
		t.Errorf("data action = %v, want create", got)
	}
}

func TestPullRequestToolNameAndSchema(t *testing.T) {
	tool := &PullRequestTool{}
	if got := tool.Name(); got != "pull_request" {
		t.Fatalf("Name() = %q, want %q", got, "pull_request")
	}
	if tool.Description() == "" {
		t.Fatal("Description() is empty")
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	if got, want := schema.Properties["action"].Enum, []string{"draft", "create"}; !reflect.DeepEqual(got, want) {
		t.Errorf("action enum = %v, want %v", got, want)
	}
	for _, prop := range []string{"publish", "base", "title", "model"} {
		if _, ok := schema.Properties[prop]; !ok {
			t.Errorf("missing property %q", prop)
		}
	}
	if got := schema.Properties["publish"].Default; got != false {
		t.Errorf("publish default = %v, want false", got)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Errorf("required = %v, want [action]", schema.Required)
	}
}

func TestPullRequestToolBuildArgs(t *testing.T) {
	tests := []struct {
		name    string
		params  map[string]any
		want    []string
		wantErr string
	}{
		{name: "draft defaults to dry-run", params: map[string]any{"action": "draft"}, want: []string{"pr", "--dry-run", "--draft"}},
		{name: "draft with publish still dry-run", params: map[string]any{"action": "draft", "publish": true}, want: []string{"pr", "--dry-run", "--draft"}},
		{name: "create defaults to dry-run", params: map[string]any{"action": "create"}, want: []string{"pr", "--dry-run"}},
		{name: "create publish false dry-run", params: map[string]any{"action": "create", "publish": false}, want: []string{"pr", "--dry-run"}},
		{name: "create publish true skips dry-run", params: map[string]any{"action": "create", "publish": true}, want: []string{"pr", "--yes"}},
		{name: "optional flags", params: map[string]any{"action": "draft", "base": "main", "title": "My title", "model": "gpt-x"}, want: []string{"pr", "--dry-run", "--draft", "--base=main", "--title=My title", "--model=gpt-x"}},
		{name: "publish with optional flags", params: map[string]any{"action": "create", "publish": true, "base": "develop", "title": "T", "model": "m"}, want: []string{"pr", "--yes", "--base=develop", "--title=T", "--model=m"}},

		{name: "invalid action", params: map[string]any{"action": "merge"}, wantErr: "action parameter must be one of"},
		{name: "missing action", params: map[string]any{}, wantErr: "action parameter must be one of"},
		{name: "non-bool publish", params: map[string]any{"action": "create", "publish": "yes"}, wantErr: "publish parameter must be a boolean"},
		{name: "flag-like base", params: map[string]any{"action": "draft", "base": "--yes"}, wantErr: "base parameter"},
		{name: "base with space", params: map[string]any{"action": "draft", "base": "a b"}, wantErr: "base parameter"},
		{name: "flag-like model", params: map[string]any{"action": "draft", "model": "-evil"}, wantErr: "model parameter"},
		{name: "model with space", params: map[string]any{"action": "draft", "model": "a b"}, wantErr: "model parameter"},
		{name: "multiline title", params: map[string]any{"action": "draft", "title": "one\ntwo"}, wantErr: "title parameter must be one line"},
		{name: "negative limit", params: map[string]any{"action": "draft", "limit": -1}, wantErr: "limit parameter cannot be negative"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tool := &PullRequestTool{}
			tool.SetWorkDir(t.TempDir())
			req, err := tool.parseParams(tc.params)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			args, err := buildPullRequestArgs(req)
			if err != nil {
				t.Fatalf("buildPullRequestArgs: %v", err)
			}
			if !reflect.DeepEqual(args, tc.want) {
				t.Fatalf("args = %#v, want %#v", args, tc.want)
			}
		})
	}
}

func TestPullRequestToolDryRunDecision(t *testing.T) {
	for _, tc := range []struct {
		req  pullRequestRequest
		want bool
	}{
		{pullRequestRequest{action: "draft"}, true},
		{pullRequestRequest{action: "draft", publish: true}, true},
		{pullRequestRequest{action: "create"}, true},
		{pullRequestRequest{action: "create", publish: true}, false},
	} {
		if got := tc.req.dryRun(); got != tc.want {
			t.Errorf("%+v dryRun() = %v, want %v", tc.req, got, tc.want)
		}
	}
}

func TestPullRequestToolExecuteValidationSkipsRunner(t *testing.T) {
	tool := &PullRequestTool{Executable: filepath.Join(t.TempDir(), "does-not-exist")}
	res, err := tool.Execute(map[string]any{"action": "bogus"})
	if err != nil {
		t.Fatalf("Execute error = %v, want nil", err)
	}
	if res == nil || res.Success || !strings.Contains(res.Error, "action parameter must be one of") {
		t.Fatalf("result = %+v, want validation failure", res)
	}
}

func TestPullRequestToolExecuteRunsCLI(t *testing.T) {
	tool := &PullRequestTool{Executable: writeFakeBuckleyWorktreePR(t)}
	tool.SetWorkDir(t.TempDir())

	res, err := tool.Execute(map[string]any{"action": "create", "base": "main"})
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("result = %+v, want success", res)
	}
	if got, want := res.Data["args"], []string{"pr", "--dry-run", "--base=main"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("data args = %v, want %v", got, want)
	}
	if got := res.Data["dry_run"]; got != true {
		t.Errorf("data dry_run = %v, want true", got)
	}

	res, err = tool.Execute(map[string]any{"action": "create", "publish": true})
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("result = %+v, want success", res)
	}
	if got, want := res.Data["args"], []string{"pr", "--yes"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("data args = %v, want %v", got, want)
	}
	if got := res.Data["dry_run"]; got != false {
		t.Errorf("data dry_run = %v, want false", got)
	}
}
