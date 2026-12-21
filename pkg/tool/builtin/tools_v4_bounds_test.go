package builtin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
