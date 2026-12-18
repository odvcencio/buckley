package builtin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeEditFixture(t *testing.T, dir, name, content string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return file
}
func checkEditFixture(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("read %s: got %q, %v, want %q", path, data, err, want)
	}
}

func TestPatchFileTool_BeginPatch(t *testing.T) {
	dir := t.TempDir()
	src := writeEditFixture(t, dir, "src", "first\r\nsecond\r\nmiddle\r\nlast\r\n")
	del := writeEditFixture(t, dir, "old", "delete me")
	tool := &PatchFileTool{}
	tool.SetWorkDir(dir)
	patch := "*** Begin Patch\n*** Update File: src\n*** Move to: dest\n@@ first\n-second\n+two\n@@\n-last\n+end\n*** End of File\n*** Delete File: old\n*** Add File: sub/new\n+line\n*** End Patch\n"
	result, err := tool.Execute(map[string]any{"patch": patch})
	if err != nil || !result.Success {
		t.Fatalf("apply: %+v, %v", result, err)
	}
	checkEditFixture(t, filepath.Join(dir, "dest"), "first\r\ntwo\r\nmiddle\r\nend\r\n")
	checkEditFixture(t, filepath.Join(dir, "sub/new"), "line\n")
	for _, path := range []string{src, del} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected removal: %s: %v", path, err)
		}
	}
}

func TestPatchFileTool_BeginPatchRejectsInvalidTargets(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		strip      int
	}{
		{"ambiguous", "*** Update File: src\n@@\n-x\n+y", 0},
		{"missing", "*** Update File: src\n@@\n-missing\n+y", 0},
		{"invalid", "*** Update File: src\n@@foo\n-x\n+y", 0},
		{"traversal", "*** Add File: dir/../file\n+x", 0},
		{"budget", "*** Add File: file\n+excessive", 0},
		{"strip", "*** Delete File: src", 1},
		{"moveOverExisting", "*** Update File: src\n*** Move to: dst", 0},
		{"duplicate", "*** Delete File: src\n*** Add File: src\n+z", 0},
		{"parentFile", "*** Add File: dst/new\n+z", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			src := writeEditFixture(t, dir, "src", "x\nx\n")
			dst := writeEditFixture(t, dir, "dst", "d")
			tool := &PatchFileTool{}
			tool.SetWorkDir(dir)
			tool.SetMaxFileSizeBytes(5)
			patch := "*** Begin Patch\n*** Add File: first\n+new\n" + tt.body + "\n*** End Patch"
			result, err := tool.Execute(map[string]any{"patch": patch, "strip": tt.strip})
			if err != nil || result.Success {
				t.Fatalf("apply: %+v, %v", result, err)
			}
			checkEditFixture(t, src, "x\nx\n")
			checkEditFixture(t, dst, "d")
			if _, err := os.Stat(filepath.Join(dir, "first")); !os.IsNotExist(err) {
				t.Fatalf("partial write: %v", err)
			}
		})
	}
}

func TestPatchFileTool_BeginPatchGuard(t *testing.T) {
	dir := t.TempDir()
	file := writeEditFixture(t, dir, "a", "abc\n")
	tool := &PatchFileTool{}
	tool.SetWorkDir(dir)
	guard := &fakeEditGuard{validateErr: errors.New("rejected")}
	tool.SetEditGuard(guard)
	result, err := tool.Execute(map[string]any{"patch": "*** Begin Patch\n*** Update File: a\n-abc\n+def\n*** End Patch"})
	if err != nil || result.Success || !strings.Contains(result.Error, "rejected") || guard.unlocks != 1 || guard.after != "def\n" {
		t.Fatalf("apply: %+v, %v, guard=%+v", result, err, guard)
	}
	checkEditFixture(t, file, "abc\n")
}

func TestPatchFileTool_BeginPatchApprovalRejectsChangedDeletion(t *testing.T) {
	dir := t.TempDir()
	file := writeEditFixture(t, dir, "old", "old content\n")
	tool := &PatchFileTool{}
	tool.SetWorkDir(dir)
	result, err := tool.PreviewBeginPatch(t.Context(), map[string]any{"patch": "*** Begin Patch\n*** Add File: first\n+first\n*** Delete File: old\n*** End Patch"})
	if err != nil || !result.Success || !strings.Contains(result.DiffPreview.UnifiedDiff, "-old content") || result.ValidateApproval == nil || result.DiffPreview.FilePath != "first" {
		t.Fatalf("preview %+v, %v", result, err)
	}
	if err := result.ValidateApproval(); err != nil {
		t.Fatal(err)
	}
	checkEditFixture(t, file, "old content\n")
	writeEditFixture(t, dir, "old", "unapproved content\n")
	if err := result.ValidateApproval(); err == nil {
		t.Fatal("changed deletion accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "first")); !os.IsNotExist(err) {
		t.Fatal("preview wrote a file")
	}
}
