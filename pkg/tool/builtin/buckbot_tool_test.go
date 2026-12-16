package builtin

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestBuckbotToolNameAndSchema(t *testing.T) {
	tool := &BuckbotTool{}
	if got := tool.Name(); got != "buckbot" {
		t.Fatalf("Name() = %q, want %q", got, "buckbot")
	}
	if tool.Description() == "" {
		t.Fatal("Description() is empty")
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Errorf("schema type = %q, want object", schema.Type)
	}
	wantProps := map[string]string{
		"action": "string", "pr": "string", "repo": "string", "scope": "string",
		"depth": "string", "post": "boolean", "model": "string", "forge": "string",
		"forge_api_url": "string", "finding_id": "string", "reason": "string",
		"status": "string", "limit": "integer",
	}
	if len(schema.Properties) != len(wantProps) {
		t.Fatalf("properties = %d, want %d (%v)", len(schema.Properties), len(wantProps), schema.Properties)
	}
	for name, typ := range wantProps {
		prop, ok := schema.Properties[name]
		if !ok {
			t.Errorf("missing property %q", name)
			continue
		}
		if prop.Type != typ {
			t.Errorf("property %q type = %q, want %q", name, prop.Type, typ)
		}
	}
	wantEnums := map[string][]string{
		"action": {"review", "review_repo", "review_pr", "history", "stats", "findings", "dismiss", "confirm"},
		"depth":  {"", "spot", "balanced", "in-depth"},
		"forge":  {"", "github", "gitlab", "forgejo", "gitea"},
	}
	for name, want := range wantEnums {
		if got := schema.Properties[name].Enum; !reflect.DeepEqual(got, want) {
			t.Errorf("property %q enum = %v, want %v", name, got, want)
		}
	}
	if got := schema.Properties["action"].Default; got != "review" {
		t.Errorf("action default = %v, want %q", got, "review")
	}
	if got := schema.Properties["post"].Default; got != false {
		t.Errorf("post default = %v, want false", got)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Errorf("required = %v, want [action]", schema.Required)
	}
}

func TestBuckbotToolBuildArgs(t *testing.T) {
	tests := []struct {
		name     string
		params   map[string]any
		wantArgs []string
		wantJSON bool
		wantErr  string
	}{
		{name: "nil params defaults to review", params: nil, wantArgs: []string{"buckbot"}},
		{name: "empty action defaults to review", params: map[string]any{"action": ""}, wantArgs: []string{"buckbot"}},
		{name: "explicit review", params: map[string]any{"action": "review"}, wantArgs: []string{"buckbot"}},
		{name: "review scope depth model", params: map[string]any{"action": "review", "scope": "branch", "depth": "balanced", "model": "m1"}, wantArgs: []string{"buckbot", "--scope", "branch", "--depth", "balanced", "--model", "m1"}},
		{name: "review ignores post and forge", params: map[string]any{"action": "review", "post": true, "forge": "gitlab"}, wantArgs: []string{"buckbot"}},
		{name: "review_repo bare", params: map[string]any{"action": "review_repo"}, wantArgs: []string{"buckbot", "repo"}},
		{name: "review_repo depth model", params: map[string]any{"action": "review_repo", "depth": "in-depth", "model": "m2"}, wantArgs: []string{"buckbot", "repo", "--depth", "in-depth", "--model", "m2"}},
		{name: "review_pr no post by default", params: map[string]any{"action": "review_pr", "pr": "42"}, wantArgs: []string{"buckbot", "pr", "42"}},
		{name: "review_pr explicit post", params: map[string]any{"action": "review_pr", "pr": "42", "post": true}, wantArgs: []string{"buckbot", "pr", "42", "--post"}},
		{name: "review_pr post false omits flag", params: map[string]any{"action": "review_pr", "pr": "42", "post": false}, wantArgs: []string{"buckbot", "pr", "42"}},
		{name: "review_pr full flags", params: map[string]any{"action": "review_pr", "pr": "https://example/pr/7", "depth": "spot", "model": "m3", "post": true, "forge": "gitlab", "forge_api_url": "https://forge.example/api"}, wantArgs: []string{"buckbot", "pr", "https://example/pr/7", "--depth", "spot", "--model", "m3", "--post", "--forge", "gitlab", "--forge-api-url", "https://forge.example/api"}},
		{name: "history bare json", params: map[string]any{"action": "history"}, wantArgs: []string{"buckbot", "history", "--json"}, wantJSON: true},
		{name: "history filters and limit", params: map[string]any{"action": "history", "repo": "o/r", "pr": "9", "limit": 5}, wantArgs: []string{"buckbot", "history", "--repo", "o/r", "--pr", "9", "--limit", "5", "--json"}, wantJSON: true},
		{name: "history float limit", params: map[string]any{"action": "history", "limit": float64(3)}, wantArgs: []string{"buckbot", "history", "--limit", "3", "--json"}, wantJSON: true},
		{name: "stats json", params: map[string]any{"action": "stats"}, wantArgs: []string{"buckbot", "stats", "--json"}, wantJSON: true},
		{name: "findings bare json", params: map[string]any{"action": "findings"}, wantArgs: []string{"buckbot", "findings", "--json"}, wantJSON: true},
		{name: "findings filters", params: map[string]any{"action": "findings", "repo": "o/r", "pr": "1", "status": "open", "limit": 10}, wantArgs: []string{"buckbot", "findings", "--repo", "o/r", "--pr", "1", "--status", "open", "--limit", "10", "--json"}, wantJSON: true},
		{name: "dismiss flags before positional", params: map[string]any{"action": "dismiss", "finding_id": "f-1", "reason": "false positive"}, wantArgs: []string{"buckbot", "dismiss", "--reason", "false positive", "--json", "f-1"}, wantJSON: true},
		{name: "confirm bare", params: map[string]any{"action": "confirm", "finding_id": "f-2"}, wantArgs: []string{"buckbot", "confirm", "--json", "f-2"}, wantJSON: true},
		{name: "whitespace trimmed", params: map[string]any{"action": " review_pr ", "pr": " 42 "}, wantArgs: []string{"buckbot", "pr", "42"}},

		{name: "invalid action", params: map[string]any{"action": "bogus"}, wantErr: "action parameter must be one of"},
		{name: "invalid depth", params: map[string]any{"action": "review", "depth": "deep"}, wantErr: "depth parameter must be one of"},
		{name: "invalid forge", params: map[string]any{"action": "review_pr", "pr": "1", "forge": "bitbucket"}, wantErr: "forge parameter must be one of"},
		{name: "review_pr missing pr", params: map[string]any{"action": "review_pr"}, wantErr: "pr parameter is required for review_pr"},
		{name: "review_pr blank pr", params: map[string]any{"action": "review_pr", "pr": "  "}, wantErr: "pr parameter is required for review_pr"},
		{name: "dismiss missing finding", params: map[string]any{"action": "dismiss"}, wantErr: "finding_id parameter is required for dismiss"},
		{name: "confirm missing finding", params: map[string]any{"action": "confirm"}, wantErr: "finding_id parameter is required for confirm"},
		{name: "flag-like pr rejected", params: map[string]any{"action": "review_pr", "pr": "--post"}, wantErr: "pr parameter must not start"},
		{name: "flag-like model rejected", params: map[string]any{"action": "review", "model": "-evil"}, wantErr: "model parameter must not start"},
		{name: "non-string pr", params: map[string]any{"action": "review_pr", "pr": 42}, wantErr: "pr parameter must be a string"},
		{name: "non-string action", params: map[string]any{"action": 1}, wantErr: "action parameter must be a string"},
		{name: "zero limit", params: map[string]any{"action": "history", "limit": 0}, wantErr: "limit parameter must be a positive integer"},
		{name: "negative limit", params: map[string]any{"action": "findings", "limit": -2}, wantErr: "limit parameter must be a positive integer"},
		{name: "garbage limit", params: map[string]any{"action": "history", "limit": "lots"}, wantErr: "limit parameter must be a positive integer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, parseJSON, err := buildBuckbotArgs(tc.params)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("err = nil, want substring %q (args=%v)", tc.wantErr, args)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErr)
				}
				if args != nil {
					t.Fatalf("args = %v, want nil on error", args)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(args, tc.wantArgs) {
				t.Fatalf("args = %#v, want %#v", args, tc.wantArgs)
			}
			if parseJSON != tc.wantJSON {
				t.Fatalf("parseJSON = %v, want %v", parseJSON, tc.wantJSON)
			}
		})
	}
}

func TestBuckbotToolExecuteValidationErrorSkipsRunner(t *testing.T) {
	called := false
	restore := buckbotRunCLI
	buckbotRunCLI = func(ctx context.Context, opts buckleyCLIRunOptions) (*Result, error) {
		called = true
		return &Result{Success: true}, nil
	}
	defer func() { buckbotRunCLI = restore }()

	tool := &BuckbotTool{}
	res, err := tool.Execute(map[string]any{"action": "review_pr"})
	if err != nil {
		t.Fatalf("Execute error = %v, want nil", err)
	}
	if called {
		t.Fatal("runner called despite validation failure")
	}
	if res == nil || res.Success || !strings.Contains(res.Error, "pr parameter is required") {
		t.Fatalf("result = %+v, want failure mentioning pr", res)
	}
}

func TestBuckbotToolExecuteDelegatesToRunner(t *testing.T) {
	var gotOpts buckleyCLIRunOptions
	restore := buckbotRunCLI
	buckbotRunCLI = func(ctx context.Context, opts buckleyCLIRunOptions) (*Result, error) {
		gotOpts = opts
		return &Result{Success: true, Data: map[string]any{"json": map[string]any{"ok": true}}}, nil
	}
	defer func() { buckbotRunCLI = restore }()

	tool := &BuckbotTool{Executable: "/tmp/buckley"}
	res, err := tool.Execute(map[string]any{"action": "findings", "status": "open", "limit": 2})
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("result = %+v, want success", res)
	}
	wantArgs := []string{"buckbot", "findings", "--status", "open", "--limit", "2", "--json"}
	if !reflect.DeepEqual(gotOpts.Args, wantArgs) {
		t.Fatalf("runner args = %#v, want %#v", gotOpts.Args, wantArgs)
	}
	if !gotOpts.ParseJSON {
		t.Fatal("ParseJSON = false, want true for findings")
	}
	if gotOpts.Executable != "/tmp/buckley" {
		t.Fatalf("Executable = %q, want tool override", gotOpts.Executable)
	}
}

func TestBuckbotToolExecuteReviewNotJSON(t *testing.T) {
	var gotOpts buckleyCLIRunOptions
	restore := buckbotRunCLI
	buckbotRunCLI = func(ctx context.Context, opts buckleyCLIRunOptions) (*Result, error) {
		gotOpts = opts
		return &Result{Success: true}, nil
	}
	defer func() { buckbotRunCLI = restore }()

	tool := &BuckbotTool{}
	if _, err := tool.Execute(map[string]any{"action": "review", "depth": "spot"}); err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if gotOpts.ParseJSON {
		t.Fatal("ParseJSON = true, want false for review")
	}
	wantArgs := []string{"buckbot", "--depth", "spot"}
	if !reflect.DeepEqual(gotOpts.Args, wantArgs) {
		t.Fatalf("runner args = %#v, want %#v", gotOpts.Args, wantArgs)
	}
}
