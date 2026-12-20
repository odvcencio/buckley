package builtin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
	"m31labs.dev/buckley/pkg/embeddings"
)

func TestToolsV4Bounds_GitDiffScanLimit(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	f := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(f, []byte("initial\n"), 0o600); err != nil {
		t.Fatalf("write initial: %v", err)
	}
	run("add", "big.txt")
	run("commit", "-m", "init")
	if err := os.WriteFile(f, []byte(strings.Repeat("x", 1024)+"\n"), 0o600); err != nil {
		t.Fatalf("write big: %v", err)
	}

	tool := &GitDiffTool{maxScanBytes: 64}
	tool.SetWorkDir(dir)
	res, err := tool.Execute(map[string]any{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Success || !strings.Contains(res.Error, "scan limit") {
		t.Fatalf("expected scan limit error, got %+v", res)
	}
}

func TestToolsV4Bounds_ExcelLimitsAndEmptyRange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.xlsx")
	f := excelize.NewFile()
	if err := f.SaveAs(path); err != nil {
		t.Fatalf("save xlsx: %v", err)
	}
	_ = f.Close()

	tool := &ExcelTool{}
	tool.SetWorkDir(dir)

	// Empty range must not panic.
	res, err := tool.Execute(map[string]any{"action": "read", "file_path": path, "range": "A1:B2"})
	if err != nil {
		t.Fatalf("read empty range: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected empty range read success, got %+v", res)
	}
	if cols, _ := res.Data["cols"].(int); cols != 0 {
		t.Fatalf("expected cols=0 for empty range, got %v", res.Data["cols"])
	}

	// Oversized batch write must be rejected.
	rows := make([]any, 1001)
	row := make([]any, 100)
	for j := range row {
		row[j] = "v"
	}
	for i := range rows {
		rows[i] = row
	}
	res, err = tool.Execute(map[string]any{"action": "write", "file_path": path, "data": rows})
	if err != nil {
		t.Fatalf("oversized write: %v", err)
	}
	if res.Success || !strings.Contains(res.Error, "exceeds maximum") {
		t.Fatalf("expected oversized excel write error, got %+v", res)
	}
}

func TestToolsV4Bounds_SemanticSearchQueryCap(t *testing.T) {
	tool := NewSemanticSearchTool(&embeddings.Searcher{})
	res, err := tool.Execute(map[string]any{"query": strings.Repeat("a", maxSemanticSearchQueryBytes+1)})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Success || !strings.Contains(res.Error, "exceeds maximum length") {
		t.Fatalf("expected query length error, got %+v", res)
	}
}
