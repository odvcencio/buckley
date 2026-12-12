package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func dirTool(t *testing.T, dir string) *ListDirectoryTool {
	t.Helper()
	tool := &ListDirectoryTool{}
	tool.SetWorkDir(dir)
	return tool
}
func dirPage(t *testing.T, tool *ListDirectoryTool, cursor string, limit int) map[string]any {
	t.Helper()
	p := map[string]any{"limit": limit}
	if cursor != "" {
		p["cursor"] = cursor
	}
	r, err := tool.ExecuteWithContext(context.Background(), p)
	if err != nil || r == nil || r.Error != "" {
		t.Fatalf("err=%v result=%+v", err, r)
	}
	return r.Data
}
func dirNames(d map[string]any) []string {
	files, _ := d["files"].([]map[string]any)
	out := []string{}
	for _, f := range files {
		out = append(out, f["name"].(string))
	}
	return out
}
func writeNames(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListDirectory_PaginationAddRemoveReflectsChanges(t *testing.T) {
	dir := t.TempDir()
	writeNames(t, dir, "a", "b", "c", "d", "e")
	tool := dirTool(t, dir)
	p1 := dirPage(t, tool, "", 2)
	if got := dirNames(p1); len(got) != 2 || got[0] != "a" {
		t.Fatalf("p1=%v", got)
	}
	p2 := dirPage(t, tool, p1["next_cursor"].(string), 2)
	if got := dirNames(p2); len(got) != 2 || got[0] != "c" {
		t.Fatalf("p2=%v", got)
	}
	writeNames(t, dir, "f")
	if err := os.Chtimes(dir, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	p3 := dirPage(t, tool, p2["next_cursor"].(string), 2)
	got := dirNames(p3)
	if len(got) != 2 || got[0] != "e" || got[1] != "f" || p3["count"] != 5 {
		t.Fatalf("p3=%v count=%v", got, p3["count"])
	}
}
func TestListDirectory_DenialChangeRechecked(t *testing.T) {
	dir := t.TempDir()
	writeNames(t, dir, "a", "b", "c", "d", "e")
	tool := dirTool(t, dir)
	p1 := dirPage(t, tool, "", 2)
	p2 := dirPage(t, tool, p1["next_cursor"].(string), 2)
	tool.deniedReadPaths = []string{filepath.Join(dir, "e")}
	p3 := dirPage(t, tool, p2["next_cursor"].(string), 2)
	if got := dirNames(p3); len(got) != 0 || p3["count"] != 4 {
		t.Fatalf("p3=%v count=%v", got, p3["count"])
	}
}
