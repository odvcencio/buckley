package builtin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDebugTool_Scope(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BUCKLEY_ENABLE_DEBUG", "")
	tool := &DebugTool{}
	tool.SetWorkDir(root)
	if res, err := tool.Execute(map[string]any{"action": "launch", "path": "."}); err != nil || !strings.Contains(res.Error, "BUCKLEY_ENABLE_DEBUG") {
		t.Fatalf("missing opt-in check = %+v, %v", res, err)
	}
	t.Setenv("BUCKLEY_ENABLE_DEBUG", "1")
	for _, p := range []map[string]any{
		{"action": "launch", "path": t.TempDir()},
		{"action": "launch", "path": ".", "command": "dlv"},
		{"action": "attach", "pid": 1},
		{"action": "threads", "session": "missing"},
	} {
		r, err := tool.Execute(p)
		if err != nil || r.Success || r.Error == "" || strings.Contains(r.Error, "launch Delve") {
			t.Fatalf("unexpected result for %+v: %+v, %v", p, r, err)
		}
	}
	if err := tool.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDebugTool_Delve(t *testing.T) {
	if os.Getenv("BUCKLEY_ENABLE_DEBUG") != "1" {
		t.Skip("set BUCKLEY_ENABLE_DEBUG=1 for local Delve integration")
	}
	if _, err := exec.LookPath("dlv"); err != nil {
		t.Skip("Delve not installed")
	}
	t.Setenv("GOWORK", "off")
	// The generated module has no source-control metadata of its own.
	t.Setenv("GOFLAGS", "-buildvcs=false")
	root := evalSymlinksFallback(t.TempDir())
	writeGoFixture(t, root, "go.mod", "module example.com/debugtest\n\ngo 1.23\n")
	writeGoFixture(t, root, "main.go", "package main\nfunc main() {\n x := 3\n println(x)\n}\n")
	tool := &DebugTool{}
	tool.SetWorkDir(root)
	t.Cleanup(func() { _ = tool.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	var session string
	call := func(action string, args map[string]any) map[string]any {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		args["action"] = action
		if session != "" {
			args["session"] = session
		}
		r, err := tool.ExecuteWithContext(ctx, args)
		if err != nil || !r.Success {
			t.Fatalf("%s: %+v, %v", action, r, err)
		}
		m, _ := r.Data[action].(map[string]any)
		return m
	}
	wait := func(reason string) map[string]any {
		t.Helper()
		for {
			event := call("wait", nil)
			if event["event"] == "stopped" {
				body := event["body"].(map[string]any)
				if body["reason"] != reason {
					t.Fatalf("unexpected stop: %+v", body)
				}
				return body
			}
			if event["event"] == "terminated" || event["timeout"] == true {
				t.Fatalf("expected %s, got %+v", reason, event)
			}
		}
	}
	session = call("launch", map[string]any{"path": "."})["session"].(string)
	if session == "" {
		t.Fatal("no session")
	}
	if r, _ := tool.Execute(map[string]any{"action": "threads", "session": "wrong"}); r.Success {
		t.Fatal("accepted wrong session")
	}
	tool.SetWorkDir(t.TempDir())
	if r, _ := tool.Execute(map[string]any{"action": "threads", "session": session}); r.Success {
		t.Fatal("accepted different workspace")
	}
	tool.SetWorkDir(root)
	call("breakpoints", map[string]any{"path": "main.go", "lines": []any{float64(4)}})
	call("configure", nil)
	wait("entry")
	threads := call("threads", nil)["threads"].([]any)
	if len(threads) == 0 {
		t.Fatal("no threads")
	}
	call("continue", map[string]any{"thread": threads[0].(map[string]any)["id"]})
	stop := wait("breakpoint")
	frames := call("stack", map[string]any{"thread": stop["threadId"]})["stackFrames"].([]any)
	top := frames[0].(map[string]any)
	if top["line"] != float64(4) {
		t.Fatalf("wrong frame: %+v", top)
	}
	scopes := call("scopes", map[string]any{"frame": top["id"]})["scopes"].([]any)
	ref := scopes[0].(map[string]any)["variablesReference"]
	vars := call("variables", map[string]any{"reference": ref})["variables"].([]any)
	if len(vars) == 0 || vars[0].(map[string]any)["name"] != "x" {
		t.Fatalf("vars = %+v", vars)
	}
	call("close", nil)
	if tool.session != nil {
		t.Fatal("session not closed")
	}
	if files, _ := filepath.Glob(filepath.Join(root, "__debug_bin*")); len(files) > 0 {
		t.Fatalf("unexpected output: %v", files)
	}
}
