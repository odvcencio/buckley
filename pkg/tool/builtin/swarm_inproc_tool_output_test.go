package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatInProcToolOutputUsesReadFilePage(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "large.txt")
	lines := make([]string, 3000)
	for n := range lines {
		lines[n] = fmt.Sprintf("line %04d %s", n+1, strings.Repeat("x", 40))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	readFile := &ReadFileTool{}
	readFile.SetWorkDir(workDir)
	result, err := readFile.Execute(map[string]any{
		"path":       "large.txt",
		"start_line": 2000,
		"end_line":   2010,
	})
	if err != nil {
		t.Fatalf("read requested page: %v", err)
	}
	if !result.Success {
		t.Fatalf("read requested page failed: %s", result.Error)
	}

	output := formatInProcToolOutput(result, nil)
	if !strings.Contains(output, "line 2000") {
		t.Errorf("formatted output does not contain requested line 2000; output starts with %q", output[:min(len(output), 120)])
	}
	if !strings.Contains(output, "line 2010") {
		t.Errorf("formatted output does not contain requested line 2010")
	}
	if strings.Contains(output, "line 0001") {
		t.Errorf("formatted output contains line 0001 outside the requested page")
	}
}

func TestFormatInProcToolOutputUsesDataWithoutAbridge(t *testing.T) {
	result := &Result{
		Success:       true,
		Data:          map[string]any{"value": "full-data"},
		DisplayData:   map[string]any{"value": "display-data"},
		ShouldAbridge: false,
	}

	output := formatInProcToolOutput(result, nil)
	if !strings.Contains(output, "full-data") {
		t.Errorf("formatted output does not contain full data: %q", output)
	}
	if strings.Contains(output, "display-data") {
		t.Errorf("formatted output unexpectedly contains display data: %q", output)
	}
}
