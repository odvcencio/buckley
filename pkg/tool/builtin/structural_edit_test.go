package builtin

import (
	"errors"
	"strings"
	"testing"
)

func TestStructuralEditTool_PreviewAndApply(t *testing.T) {
	dir := t.TempDir()
	src := "package a\n// oldFn(arg)\nvar s = \"oldFn(arg)\"\nvar x = oldFn(f(1))\n"
	file := writeEditFixture(t, dir, "a.go", src)
	tool := &StructuralEditTool{}
	tool.SetWorkDir(dir)
	params := map[string]any{"path": "a.go", "pattern": "oldFn(__arg)", "replacement": "newFn(__arg)"}
	res, err := tool.Execute(params)
	if err != nil || !res.Success || !strings.Contains(res.Data["diff"].(string), "newFn(f(1))") {
		t.Fatalf("preview: %+v, %v", res, err)
	}
	checkEditFixture(t, file, src)
	params["apply"], params["digest"] = true, res.Data["digest"]
	approval, err := tool.Preview(params)
	if err != nil || !approval.Success || approval.ValidateApproval == nil {
		t.Fatalf("approval: %+v, %v", approval, err)
	}
	writeEditFixture(t, dir, "a.go", src+"// changed\n")
	res, err = tool.Execute(params)
	if err != nil || res.Success || approval.ValidateApproval() == nil {
		t.Fatalf("stale: %+v, %v", res, err)
	}
	writeEditFixture(t, dir, "a.go", src)
	params["replacement"] = "different(__arg)"
	if res, _ := tool.Execute(params); res.Success {
		t.Fatal("digest reused with a different replacement")
	}
	params["replacement"] = "newFn(__arg)"
	guard := &fakeEditGuard{validateErr: errors.New("denied")}
	tool.SetEditGuard(guard)
	res, err = tool.Execute(params)
	if err != nil || res.Success || guard.unlocks != 1 {
		t.Fatalf("guard: %+v, %v", res, err)
	}
	checkEditFixture(t, file, src)
	params["path"] = approval.DiffPreview.FilePath
	guard.validateErr = nil
	res, err = tool.Execute(params)
	if err != nil || !res.Success {
		t.Fatalf("apply: %+v, %v", res, err)
	}
	checkEditFixture(t, file, strings.Replace(src, "oldFn(f(1))", "newFn(f(1))", 1))
}

func TestStructuralEditTool_FailClosed(t *testing.T) {
	tool := &StructuralEditTool{}
	for _, tt := range []struct{ body, pattern, repl string }{
		{"old(a)+old(b)", "old(__a)", "next(__a)"},
		{"old(a)", "old(__a)", "next(__other)"},
		{"old(a,b)", "old(__a,__a)", "next(__a)"},
		{"old(/*comment*/a)", "old(__a)", "next(__a)"},
		{"old(a)", "old(__a)", "bad("},
	} {
		if _, err := tool.rewriteGoExpression("package a\nvar x = "+tt.body, tt.pattern, tt.repl); err == nil {
			t.Errorf("unexpected success for %+v", tt)
		}
	}
}
