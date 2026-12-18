package experiment_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

const editProtocolsFixture = "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Keep() int {\n\treturn 2\n}\n"

type editCase struct {
	name   string
	tool   func() corpusTool
	params map[string]any
	reject bool
}
type corpusTool interface {
	SetWorkDir(string)
	Execute(map[string]any) (*builtin.Result, error)
}

func editCorpus() []editCase {
	edit := func() corpusTool { return &builtin.EditFileTool{} }
	decl := func() corpusTool { return &builtin.EditDeclTool{} }
	patch := func() corpusTool { return &builtin.PatchFileTool{} }
	return []editCase{
		{"exact", edit, map[string]any{"path": "fixture.go", "old_string": "return 1", "new_string": "return 10"}, false},
		{"line snapshot", edit, map[string]any{"path": "fixture.go", "start_line": 4, "end_line": 4, "snapshot": builtin.FileSnapshotTag(editProtocolsFixture), "new_string": "\treturn 10"}, false},
		{"whitespace", edit, map[string]any{"path": "fixture.go", "old_string": "  return 1", "new_string": "\treturn 10", "whitespace_tolerant": true}, false},
		{"declaration", decl, map[string]any{"path": "fixture.go", "symbol": "Alpha", "replacement": "func Alpha() int {\n\treturn 10\n}"}, false},
		{"unified", patch, map[string]any{"patch": "--- fixture.go\n+++ fixture.go\n@@ -3,3 +3,3 @@\n func Alpha() int {\n-\treturn 1\n+\treturn 10\n }\n"}, false},
		{"begin patch", patch, map[string]any{"patch": "*** Begin Patch\n*** Update File: fixture.go\n@@\n-\treturn 1\n+\treturn 10\n*** End Patch\n"}, false},
		{"ambiguous", edit, map[string]any{"path": "fixture.go", "old_string": "return", "new_string": "changed"}, true},
		{"stale snapshot", edit, map[string]any{"path": "fixture.go", "start_line": 4, "end_line": 4, "snapshot": "stale", "new_string": "changed"}, true},
		{"missing declaration", decl, map[string]any{"path": "fixture.go", "symbol": "Missing", "replacement": "func Changed() {}"}, true},
		{"stale patch", patch, map[string]any{"patch": "*** Begin Patch\n*** Update File: fixture.go\n@@\n-\treturn 99\n+\treturn 10\n*** End Patch\n"}, true},
	}
}

func runEditCase(t testing.TB, root string, c editCase) {
	t.Helper()
	path := filepath.Join(root, "fixture.go")
	if err := os.WriteFile(path, []byte(editProtocolsFixture), 0600); err != nil {
		t.Fatal(err)
	}
	tool := c.tool()
	tool.SetWorkDir(root)
	result, err := tool.Execute(c.params)
	if err != nil || result == nil || result.Success == c.reject {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := editProtocolsFixture
	if !c.reject {
		want = strings.Replace(want, "return 1", "return 10", 1)
	}
	if string(got) != want {
		t.Fatalf("unexpected bytes after edit: %q; want %q", got, want)
	}
}

func TestEditProtocols_Corpus(t *testing.T) {
	for _, c := range editCorpus() {
		t.Run(c.name, func(t *testing.T) { runEditCase(t, t.TempDir(), c) })
	}
}

func BenchmarkEditProtocols(b *testing.B) {
	for _, c := range editCorpus() {
		if c.reject {
			continue
		}
		b.Run(c.name, func(b *testing.B) {
			root := b.TempDir()
			for b.Loop() {
				runEditCase(b, root, c)
			}
		})
	}
}
