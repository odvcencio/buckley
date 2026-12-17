package hunt

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type huntStubAnalyzer struct {
	calls int
}

func (a *huntStubAnalyzer) Name() string { return "stub" }
func (a *huntStubAnalyzer) Analyze(string) ([]ImprovementSuggestion, error) {
	a.calls++
	return []ImprovementSuggestion{{
		ID:        "stub-1",
		Rationale: "stub suggestion",
		Severity:  5,
		Effort:    "small",
	}}, nil
}

func TestEngine_ScanBypassesCacheOnDirtyWorkingTree(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")
	filePath := filepath.Join(repo, "main.go")
	if err := os.WriteFile(filePath, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	runGit("add", "main.go")
	runGit("commit", "-m", "init")

	analyzer := &huntStubAnalyzer{}
	engine := NewEngine(repo)
	engine.AddAnalyzer(analyzer)

	if _, err := engine.Scan(); err != nil {
		t.Fatalf("first clean Scan: %v", err)
	}
	if _, err := engine.Scan(); err != nil {
		t.Fatalf("second clean Scan: %v", err)
	}
	if analyzer.calls != 1 {
		t.Fatalf("expected clean repo to hit cache (1 call), got %d", analyzer.calls)
	}

	if err := os.WriteFile(filePath, []byte("package main\n// TODO: dirty edit\n"), 0o644); err != nil {
		t.Fatalf("dirty write main.go: %v", err)
	}
	if _, err := engine.Scan(); err != nil {
		t.Fatalf("dirty Scan: %v", err)
	}
	if analyzer.calls != 2 {
		t.Fatalf("expected dirty working tree to bypass stale HEAD cache (2 calls), got %d", analyzer.calls)
	}
}
