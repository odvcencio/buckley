package builtin

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/language"
)

func TestLanguageServer_EditPositions(t *testing.T) {
	text := "one\r\n🌴cat\r\n"
	pos := func(column int) language.Position { return language.Position{Line: 1, Character: column} }
	edit := func(start, end int) language.TextEdit {
		return language.TextEdit{Range: language.Range{Start: pos(start), End: pos(end)}, NewText: "dog"}
	}
	if got, err := applyLanguageEdits(text, []language.TextEdit{edit(2, 5)}, 100); err != nil || got != "one\r\n🌴dog\r\n" {
		t.Fatalf("UTF16 edit = %q, %v", got, err)
	}
	for _, tc := range []struct {
		name  string
		edits []language.TextEdit
		limit int64
	}{
		{"split surrogate", []language.TextEdit{edit(1, 2)}, 100},
		{"overlap", []language.TextEdit{edit(2, 4), edit(3, 5)}, 100},
		{"past EOL", []language.TextEdit{edit(2, 6)}, 100},
		{"backward", []language.TextEdit{edit(4, 3)}, 100},
		{"over budget", []language.TextEdit{edit(2, 3)}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := applyLanguageEdits(text, tc.edits, tc.limit); err == nil {
				t.Fatal("expected invalid edit to fail")
			}
		})
	}
}

func writeGoFixture(t *testing.T, root, name, content string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, []byte(content), 0640); err != nil {
		t.Fatal(err)
	}
	return path
}

type renameGuard struct {
	fakeEditGuard
	paths []string
}

func (g *renameGuard) LockFiles(paths []string) (func() error, error) {
	g.paths = paths
	return g.LockEdit(paths[0])
}

func TestLanguageServer_RenameGuards(t *testing.T) {
	root := evalSymlinksFallback(t.TempDir())
	ctx := t.Context()
	tool := &LanguageServerTool{}
	tool.SetWorkDir(root)
	a := writeGoFixture(t, root, "a.go", "Old")
	b := writeGoFixture(t, root, "b.go", "Old")
	edits := []language.TextEdit{{Range: language.Range{End: language.Position{Character: 3}}, NewText: "New"}}
	edit := language.WorkspaceEdit{Changes: map[string][]language.TextEdit{language.FileURI(a): edits, language.FileURI(b): edits}}
	res, err := tool.rename(ctx, root, a, "Old", edit, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.DiffPreview == nil || !strings.Contains(res.DiffPreview.UnifiedDiff, "b.go") || res.ValidateApproval == nil || res.ValidateApproval() != nil {
		t.Fatalf("invalid preview: %+v", res)
	}
	p := map[string]any{"apply": true, "files": []any{"a.go"}, "digest": res.Data["digest"]}
	if _, err := tool.rename(ctx, root, a, "Old", edit, p, false); err == nil {
		t.Fatal("incomplete file list accepted")
	}
	p["files"] = res.Data["files"]
	guard := &renameGuard{}
	guard.validateErr = errors.New("denied")
	tool.SetEditGuard(guard)
	if _, err := tool.rename(ctx, root, a, "Old", edit, p, false); !errors.Is(err, guard.validateErr) || guard.unlocks != 1 || !slices.Equal(guard.paths, []string{a, b}) {
		t.Fatalf("guard = %+v, %v", guard, err)
	}
	guard.validateErr = nil
	guard.onFirstLock = func() { writeGoFixture(t, root, "b.go", "changed") }
	if _, err := tool.rename(ctx, root, a, "Old", edit, p, false); err == nil || res.ValidateApproval() == nil {
		t.Fatal("stale approval accepted")
	}
	for path, want := range map[string]string{a: "Old", b: "changed"} {
		if body, err := os.ReadFile(path); err != nil || string(body) != want {
			t.Fatalf("%s = %q, %v", path, body, err)
		}
	}
	if _, err := tool.rename(ctx, root, a, "Old", edit, p, false); err == nil {
		t.Fatal("stale digest accepted")
	}
	for _, target := range []string{"file://remote/a.go", language.FileURI(writeGoFixture(t, t.TempDir(), "escape.go", "Old"))} {
		bad := language.WorkspaceEdit{Changes: map[string][]language.TextEdit{target: edits}}
		if _, err := tool.rename(ctx, root, a, "Old", bad, nil, true); err == nil {
			t.Fatalf("unsafe target accepted: %q", target)
		}
	}
}

func TestLanguageServer_Gopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	root := evalSymlinksFallback(t.TempDir())
	writeGoFixture(t, root, "go.mod", "module example.com/sample\n\ngo 1.23\n")
	src := "package sample\nfunc Get() int { return 1 }\n"
	a := writeGoFixture(t, root, "a.go", src)
	b := writeGoFixture(t, root, "b.go", "package sample\nvar X = Get()\nconst Label = \"Get\"\nfunc f(Get int) int { return Get }\n")
	tool := &LanguageServerTool{}
	tool.SetWorkDir(root)
	params := map[string]any{"path": "b.go", "line": 2, "column": 9}
	query := func(action string) *Result {
		t.Helper()
		params["action"] = action
		r, err := tool.ExecuteWithContext(t.Context(), params)
		if err != nil || !r.Success {
			t.Fatalf("%s: %+v, %v", action, r, err)
		}
		return r
	}
	if got := query("definition").Data["definition"].([]language.Definition); len(got) != 1 || got[0].URI != language.FileURI(a) {
		t.Fatalf("definition = %+v", got)
	}
	if got := query("references").Data["references"].([]language.Location); len(got) != 2 {
		t.Fatalf("references = %+v", got)
	}
	if got := query("hover").Data["hover"].(*language.Hover); got == nil || !strings.Contains(string(got.Contents), "Get") {
		t.Fatalf("hover = %+v", got)
	}
	query("code_actions")
	if got, ok := goDocumentDiagnostics(t.Context(), root, b); !ok || got != "" {
		t.Fatalf("clean diagnostics = %q, %v", got, ok)
	}
	params["new_name"] = "Read"
	preview := query("rename").Data
	if !slices.Equal(preview["files"].([]string), []string{"a.go", "b.go"}) || preview["applied"] != false {
		t.Fatalf("preview = %+v", preview)
	}
	if got, _ := os.ReadFile(a); string(got) != src {
		t.Fatal("preview changed source")
	}
	params["apply"], params["digest"], params["files"] = true, preview["digest"], preview["files"]
	if query("rename").Data["applied"] != true {
		t.Fatal("rename was not applied")
	}
	for path, want := range map[string]string{
		a: strings.Replace(src, "Get", "Read", 1),
		b: "package sample\nvar X = Read()\nconst Label = \"Get\"\nfunc f(Get int) int { return Get }\n",
	} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s got %q, %v", path, got, err)
		}
	}
	writeGoFixture(t, root, "b.go", "package sample\nvar X = Undefined\n")
	delete(params, "apply")
	if got := query("diagnostics").Data["diagnostics"].([]language.Diagnostic); len(got) == 0 || !strings.Contains(got[0].Message, "Undefined") {
		t.Fatalf("diagnostics = %+v", got)
	}
	if got, ok := goDocumentDiagnostics(context.Background(), root, b); !ok || !strings.Contains(got, "b.go:2:9:") {
		t.Fatalf("post edit = %q, %v", got, ok)
	}
}
