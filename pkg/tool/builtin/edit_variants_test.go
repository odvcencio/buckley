package builtin

import (
	"strings"
	"testing"
)

func TestEditFileTool_TaggedEdit(t *testing.T) {
	dir := t.TempDir()
	src := "same\r\nsame\r\n"
	file := writeEditFixture(t, dir, "a", src)
	read := &ReadFileTool{}
	read.SetWorkDir(dir)
	page, err := read.Execute(map[string]any{"path": "a", "start_line": 2})
	if err != nil || !page.Success {
		t.Fatalf("read: %+v, %v", page, err)
	}
	tag := page.DisplayData["page"].(map[string]any)["snapshot"]
	if tag != FileSnapshotTag(src) {
		t.Fatalf("expected full-file snapshot, got %v", tag)
	}
	tool := &EditFileTool{}
	tool.SetWorkDir(dir)
	edit := map[string]any{"path": "a", "snapshot": tag, "start_line": float64(2), "end_line": 2, "new_string": "changed"}
	preview, err := tool.Preview(edit)
	if err != nil || !preview.Success || !strings.Contains(preview.DiffPreview.UnifiedDiff, "changed") {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	checkEditFixture(t, file, src)
	result, err := tool.Execute(edit)
	if err != nil || !result.Success {
		t.Fatalf("edit: %+v, %v", result, err)
	}
	checkEditFixture(t, file, "same\r\nchanged\r\n")
	result, err = tool.Execute(edit)
	if err != nil || result.Success || !strings.Contains(result.Error, "stale") {
		t.Fatalf("stale: %+v, %v", result, err)
	}
	writeEditFixture(t, dir, "a", src)
	tool.Guard = &fakeEditGuard{onFirstLock: func() { writeEditFixture(t, dir, "a", "modified\nsame\n") }}
	result, err = tool.Execute(edit)
	if err != nil || result.Success || !strings.Contains(result.Error, "stale") {
		t.Fatalf("stale at lock: %+v, %v", result, err)
	}
	checkEditFixture(t, file, "modified\nsame\n")
}

func TestEditFileTool_TolerantEdit(t *testing.T) {
	for _, tt := range []struct {
		name, source, old, repl, want string
		success                       bool
	}{
		{"indent", "  old  \n  next\n", "old\nnext", "new\n  nested", "  new\n    nested\n", true},
		{"differentIndent", "\treturn 1\n", "  return 1", "\treturn 10", "\treturn 10\n", true},
		{"ambiguous", " old\nold\n", "old", "new", " old\nold\n", false},
		{"internalWhitespace", " old  name\n", "old name", "new", " old  name\n", false},
		{"empty", "abc", " ", "new", "abc", false},
		{"delete", "first\n old\nlast", "old", "", "first\nlast", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			file := writeEditFixture(t, dir, "a", tt.source)
			tool := &EditFileTool{}
			tool.SetWorkDir(dir)
			result, err := tool.Execute(map[string]any{"path": "a", "old_string": tt.old, "new_string": tt.repl, "whitespace_tolerant": true})
			if err != nil || result.Success != tt.success {
				t.Fatalf("edit: %+v, %v", result, err)
			}
			checkEditFixture(t, file, tt.want)
		})
	}
}

func TestEditFileTool_ProviderPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"batch", map[string]any{"edits": []any{edit("original", "cedar")}}, "cedar"},
		{"exact", map[string]any{"old_string": "original", "new_string": "cedar"}, "cedar"},
		{"line", map[string]any{"snapshot": FileSnapshotTag("original"), "start_line": 1, "end_line": 1, "new_string": "cedar"}, "cedar"},
		{"whitespace", map[string]any{"old_string": " original ", "new_string": "cedar", "whitespace_tolerant": true}, "cedar"},
		{"stale", map[string]any{"old_string": "original", "new_string": "cedar", "snapshot": "stale"}, "original"},
		{"mixed", map[string]any{"edits": []any{edit("original", "cedar")}, "start_line": 1}, "original"},
		{"invalid", map[string]any{"old_string": "original", "new_string": "cedar", "end_line": "0"}, "original"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, got := runMixedEdit(t, "original", func(path string) map[string]any {
				params := map[string]any{
					"path": path, "edits": []any{}, "old_string": "", "new_string": "", "replace_all": false,
					"snapshot": "", "start_line": float64(0), "end_line": float64(0), "whitespace_tolerant": false,
				}
				for key, v := range tc.fields {
					params[key] = v
				}
				return params
			})
			if result.Success != (tc.want != "original") || got != tc.want {
				t.Fatalf("result=%+v file=%q want %q", result, got, tc.want)
			}
		})
	}
}
