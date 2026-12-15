package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const declToolTestMethods = "package sample\n\ntype Bar struct{}\n\nfunc (b *Bar) Baz() string {\n\treturn \"baz\"\n}\n\nfunc Alpha() int {\n\treturn 1\n}\n"

func TestReadDeclTool_ReadsFunctionAndMethod(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "methods.go"), []byte(declToolTestMethods), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &ReadDeclTool{}
	tool.SetWorkDir(dir)

	res, err := tool.Execute(map[string]any{"path": "methods.go", "symbol": "Bar.Baz"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if res.Data["path"] != "methods.go" {
		t.Errorf("path = %v, want methods.go", res.Data["path"])
	}
	if symbol, _ := res.Data["symbol"].(string); !strings.Contains(symbol, "Baz") {
		t.Errorf("symbol = %q, want it to contain Baz", symbol)
	}
	if kind, _ := res.Data["kind"].(string); !strings.Contains(kind, "method") {
		t.Errorf("kind = %q, want it to contain method", kind)
	}
	if res.Data["start_line"] != 5 || res.Data["end_line"] != 7 {
		t.Errorf("span = %v-%v, want 5-7", res.Data["start_line"], res.Data["end_line"])
	}
	if want := "func (b *Bar) Baz() string {\n\treturn \"baz\"\n}"; res.Data["content"] != want {
		t.Errorf("content = %q, want %q", res.Data["content"], want)
	}

	res, err = tool.Execute(map[string]any{"path": "methods.go", "symbol": "Alpha"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if res.Data["symbol"] != "Alpha" {
		t.Errorf("symbol = %v, want Alpha", res.Data["symbol"])
	}
	if res.Data["start_line"] != 9 || res.Data["end_line"] != 11 {
		t.Errorf("span = %v-%v, want 9-11", res.Data["start_line"], res.Data["end_line"])
	}
	if want := "func Alpha() int {\n\treturn 1\n}"; res.Data["content"] != want {
		t.Errorf("content = %q, want %q", res.Data["content"], want)
	}

	// Listing mode when symbol is omitted.
	listRes, err := tool.Execute(map[string]any{"path": "methods.go"})
	if err != nil || !listRes.Success {
		t.Fatalf("list Execute = (%+v, %v), want success", listRes, err)
	}
	decls, ok := listRes.Data["declarations"].([]map[string]any)
	if !ok || len(decls) < 2 {
		t.Fatalf("expected >= 2 listed declarations, got %#v", listRes.Data["declarations"])
	}
}

func TestEditDeclTool_ReplacesDeclarationAndReportsDiagnostics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	content := "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Keep() int {\n\treturn 2\n}\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &EditDeclTool{}
	tool.SetWorkDir(dir)

	res, err := tool.Execute(map[string]any{
		"path":        "a.go",
		"symbol":      "Alpha",
		"replacement": "func Alpha() int {\n\treturn 42\n}\n",
	})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if res.Data["path"] != "a.go" || res.Data["symbol"] != "Alpha" {
		t.Errorf("path/symbol = %v/%v, want a.go/Alpha", res.Data["path"], res.Data["symbol"])
	}
	if res.Data["old_start_line"] != 3 || res.Data["old_end_line"] != 5 || res.Data["new_end_line"] != 5 {
		t.Errorf("lines = old %v-%v new_end %v, want 3-5/5", res.Data["old_start_line"], res.Data["old_end_line"], res.Data["new_end_line"])
	}
	if res.Data["diagnostics"] != "" {
		t.Errorf("diagnostics = %q, want empty", res.Data["diagnostics"])
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "package sample\n\nfunc Alpha() int {\n\treturn 42\n}\n\nfunc Keep() int {\n\treturn 2\n}\n"
	if string(data) != want {
		t.Errorf("file content = %q, want %q", data, want)
	}

	// A syntactically invalid replacement still applies (matching
	// overlay.EditDecl) but its diagnostics are reported.
	res, err = tool.Execute(map[string]any{
		"path":        "a.go",
		"symbol":      "Alpha",
		"replacement": "func Alpha() int {\n\treturn 43\n",
	})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if res.Data["old_start_line"] != 3 || res.Data["old_end_line"] != 5 || res.Data["new_end_line"] != 4 {
		t.Errorf("lines = old %v-%v new_end %v, want 3-5/4", res.Data["old_start_line"], res.Data["old_end_line"], res.Data["new_end_line"])
	}
	if diagnostics, _ := res.Data["diagnostics"].(string); diagnostics == "" {
		t.Error("diagnostics = empty, want syntax diagnostics for invalid replacement")
	}
}

func TestEditDeclTool_DeleteAndBatchEditDeclsGuard(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.go")
	origA := "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Keep() int {\n\treturn 2\n}\n"
	if err := os.WriteFile(pathA, []byte(origA), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := &fakeEditGuard{}
	delTool := &EditDeclTool{Guard: guard}
	delTool.SetWorkDir(dir)

	res, err := delTool.Execute(map[string]any{
		"path":   "a.go",
		"symbol": "Alpha",
		"delete": true,
	})
	if err != nil {
		t.Fatalf("delete Execute error: %v", err)
	}
	if !res.Success || res.Data["deleted"] != true {
		t.Fatalf("expected delete success, got %+v", res)
	}
	if guard.lockedPath != pathA || guard.validatedPath != pathA || guard.unlocks != 1 {
		t.Fatalf("expected guard lock/validate/unlock on %s, got locked=%q validated=%q unlocks=%d", pathA, guard.lockedPath, guard.validatedPath, guard.unlocks)
	}

	batchTool := &BatchEditDeclsTool{Guard: guard}
	batchTool.SetWorkDir(dir)
	res, err = batchTool.Execute(map[string]any{
		"edits": []any{
			map[string]any{
				"path":        "a.go",
				"symbol":      "Keep",
				"replacement": "func Keep() int {\n\treturn 99\n}",
			},
		},
	})
	if err != nil {
		t.Fatalf("batch Execute error: %v", err)
	}
	if !res.Success || res.Data["count"] != 1 {
		t.Fatalf("expected batch success, got %+v", res)
	}
	if guard.unlocks != 2 || !strings.Contains(guard.after, "return 99") {
		t.Fatalf("expected second guard cycle with return 99, got unlocks=%d after=%q", guard.unlocks, guard.after)
	}
}

type declLockOrderGuard struct {
	mu sync.Mutex
}

func (g *declLockOrderGuard) ValidateEdit(string, string, string) error { return nil }
func (g *declLockOrderGuard) LockEdit(string) (func() error, error) {
	g.mu.Lock()
	return func() error {
		g.mu.Unlock()
		return nil
	}, nil
}

func TestEditDeclTool_LockBeforeReadConcurrentSafe(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "c.go")
	orig := "package sample\n\nfunc One() int {\n\treturn 1\n}\n\nfunc Two() int {\n\treturn 2\n}\n"
	if err := os.WriteFile(file, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &declLockOrderGuard{}
	var wg sync.WaitGroup
	for _, spec := range []struct {
		sym  string
		body string
	}{
		{"One", "func One() int {\n\treturn 10\n}"},
		{"Two", "func Two() int {\n\treturn 20\n}"},
	} {
		wg.Add(1)
		go func(sym, body string) {
			defer wg.Done()
			tool := &EditDeclTool{Guard: guard}
			tool.SetWorkDir(dir)
			res, err := tool.Execute(map[string]any{"path": "c.go", "symbol": sym, "replacement": body})
			if err != nil || !res.Success {
				t.Errorf("concurrent EditDecl(%s) failed: res=%+v err=%v", sym, res, err)
			}
		}(spec.sym, spec.body)
	}
	wg.Wait()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "return 10") || !strings.Contains(got, "return 20") {
		t.Fatalf("concurrent EditDecl lost an update:\n%s", got)
	}
}
