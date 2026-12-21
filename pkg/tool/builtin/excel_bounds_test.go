//go:build !buckley_slim

package builtin

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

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
